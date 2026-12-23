// Command faults breaks a Passify server of its own in the middle of its
// work and checks what is left; see run.sh.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"passify/scripts/internal/testserver"
)

// kase is one thing Passify does, and how to tell that it survived.
type kase struct {
	name, about string
	nodes       int
	images      []string
	run         func(*lab) error
	disk        int // MiB, for the cases that fill it
}

var cases = []kase{
	{"deploy", "kill during a deploy of an app with a volume-less container", 1, []string{appImage}, killApp, 0},
	{"broken-deploy", "kill while a version that never gets healthy is tried", 1, []string{appImage}, killBroken, 0},
	{"database-deploy", "kill during a deploy of a database, which stops the old container first", 1, []string{dbImage}, killDatabase, 0},
	{"compose-deploy", "kill during a deploy of a compose stack", 1, []string{appImage}, killCompose, 0},
	{"stop-start", "kill during stop, start and restart", 1, []string{appImage}, killLifecycle, 0},
	{"delete", "kill while a service is deleted with its data", 1, []string{appImage}, killDelete, 0},
	{"backup", "kill during a backup of a database and a volume, and of Passify itself", 1, []string{appImage, dbImage, "alpine:3"}, killBackup, 0},
	{"restore", "kill during the restore of a database and of a volume", 1, []string{appImage, dbImage, "alpine:3"}, killRestore, 0},
	{"upgrade", "kill during a database upgrade to a new major version", 1, []string{appImage, dbImage, newDBImage, "alpine:3"}, killUpgrade, 0},
	{"shared-bucket", "kill while shared buckets are made, deleted, stopped and started", 1, []string{appImage, "dxflrs/garage:v2.6.0", "alpine:3"}, killBucket, 0},
	{"update", "kill while Passify replaces its own binary and starts the new one", 1, []string{appImage}, killUpdate, 0},
	{"compose-move", "kill while a database moves out of a compose stack", 1, []string{appImage, dbImage, "alpine:3"}, killConvert, 0},
	{"move", "kill, and cut the link, while a database and an app move to another server with their data", 2, []string{appImage, dbImage, "alpine:3"}, killMove, 0},
	{"second-server", "lose the second server for a while (--lost) during deploys to it", 2, []string{appImage}, lostServer, 0},
	{"docker", "make Docker hang for half a minute, and cut the power during deploys", 1, []string{appImage, dbImage}, dockerGone, 0},
	{"disk", "fill the disk Passify's data is on", 1, []string{appImage}, diskFull, 0},
	{"disk-deploy", "fill the server's whole disk around deploys of an app, a database, a stack and a site", 1, []string{appImage, dbImage}, fullDeploy, 4000},
	{"disk-backup", "fill the server's whole disk around backups of an app, a database and Passify itself", 1, []string{appImage, dbImage, "alpine:3"}, fullBackup, 4000},
	{"disk-upgrade", "fill the server's whole disk around database upgrades", 1, []string{appImage, dbImage, newDBImage, "alpine:3"}, fullUpgrade, 4000},
	{"disk-ship", "fill either server's disk while a site is sent to the second one", 2, []string{appImage}, fullShip, 9000},
	{"proxy", "remove the proxy container", 1, []string{appImage}, proxyRemoved, 0},
}

// lab is one case's server and what it found.
type lab struct {
	*testserver.Server
	name  string
	bin   string // the passifyd under test
	cli   string // the passify command
	lost  time.Duration
	stuck map[string]bool // operations already reported as running for ever

	mu       sync.Mutex
	problems []string // something is lost, stuck, or shown wrongly
	outages  []string // down, though Passify says so
	kills    int
	missed   int // kills after the operation had ended
	log      strings.Builder
}

func (l *lab) problem(format string, a ...any) {
	l.note(&l.problems, "✗ ", fmt.Sprintf(format, a...))
}
func (l *lab) outage(format string, a ...any) { l.note(&l.outages, "! ", fmt.Sprintf(format, a...)) }

func (l *lab) note(list *[]string, mark, s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	*list = append(*list, s)
	fmt.Fprintf(&l.log, "    %s%s\n", mark, s)
	fmt.Fprintf(os.Stderr, "  %s: %s%s\n", l.name, mark, s) // as it is found; some cases take minutes
}

func (l *lab) say(format string, a ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(&l.log, "    "+format+"\n", a...)
}

func main() {
	fleet := flag.String("fleet", "", "fleet.sh (run.sh sets it)")
	cli := flag.String("cli", "", "the passify command (run.sh sets it)")
	jobs := flag.Int("jobs", 3, "cases that run side by side")
	lost := flag.Duration("lost", time.Minute, "how long the second server is away; over 5m only its link is cut")
	keep := flag.Bool("keep", false, "leave the servers of failed cases running")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "run.sh [flags] <passifyd> [case…]\n\nCases:")
		for _, c := range cases {
			fmt.Fprintf(os.Stderr, "  %-16s %s\n", c.name, c.about)
		}
		fmt.Fprintln(os.Stderr, "\nFlags:")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() < 1 {
		flag.Usage()
		os.Exit(2)
	}
	todo := cases
	if names := flag.Args()[1:]; len(names) > 0 {
		todo = nil
		for _, n := range names {
			i := slices.IndexFunc(cases, func(c kase) bool { return c.name == n })
			if i < 0 {
				fmt.Fprintf(os.Stderr, "no case %q\n", n)
				os.Exit(2)
			}
			todo = append(todo, cases[i])
		}
	}

	var mu sync.Mutex
	running := map[*lab]bool{}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		<-stop
		mu.Lock()
		for l := range running {
			_, _ = l.Fleet("down")
		}
		os.Exit(130)
	}()

	began := time.Now()
	failed := 0
	testserver.Parallel(len(todo), *jobs, func(i int) error {
		c := todo[i]
		l := &lab{Server: testserver.New(*fleet, "faults-"+c.name, c.nodes), name: c.name, bin: flag.Arg(0), cli: *cli, lost: *lost}
		l.Disk = c.disk
		mu.Lock()
		running[l] = true
		mu.Unlock()
		at := time.Now()
		err := l.Up(flag.Arg(0), c.images...)
		if err == nil {
			err = c.run(l)
		}
		if l.missed*2 > l.kills {
			l.problem("%d of %d faults came too late to interrupt anything", l.missed, l.kills)
		}
		bad := err != nil || len(l.problems) > 0 || len(l.outages) > 0
		serverLog := ""
		if err != nil {
			serverLog, _ = l.Fleet("logs", "main")
		}
		if bad && *keep {
			l.say("kept: FLEET=%s %s env|down", l.Name, *fleet)
		} else {
			_, _ = l.Fleet("down")
		}
		mu.Lock()
		defer mu.Unlock()
		delete(running, l)
		verdict := "✓"
		if bad {
			verdict = "✗"
			failed++
		}
		fmt.Printf("%s %s: %d faults (%d too late), %d problems, %d outages (%.0fs)\n%s", verdict, c.name, l.kills, l.missed, len(l.problems), len(l.outages), time.Since(at).Seconds(), l.log.String())
		if err != nil {
			fmt.Printf("    the case stopped: %v\n%s\n", err, testserver.Tail(serverLog, 2500))
		}
		return nil
	})
	if failed > 0 {
		fmt.Printf("\n✗ %d of %d cases failed (%.0fs)\n", failed, len(todo), time.Since(began).Seconds())
		os.Exit(1)
	}
	fmt.Printf("\n✓ All %d cases passed (%.0fs)\n", len(todo), time.Since(began).Seconds())
}
