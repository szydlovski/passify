// Command stress runs load tests against a Passify server of its own; see
// run.sh.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"passify/scripts/internal/testserver"
)

// scenario is one load test. seed fills a fresh server once; run measures
// it, and is repeated with each build on the same data.
type scenario struct {
	name, about string
	nodes       int
	images      []string
	seed        func(*lab) error
	run         func(*lab, *result) error
}

var scenarios = []scenario{
	{"services", "pages, search and routes with many services, one reader and twenty", 1, []string{appImage}, seedServices, runServices},
	{"panel", "the panel in a browser with many services, on a fast and a slow connection", 1, []string{appImage}, seedServices, runPanel},
	{"deploys", "20 deploys at once, then the same service again and again", 1, []string{appImage}, seedDeploys, runDeploys},
	{"traffic", "steady requests to an app that is deployed 20 times and to a compose stack next to it", 1, []string{appImage}, seedTraffic, runTraffic},
	{"history", "10,000 operations and all the metrics and traffic Passify keeps", 1, []string{appImage}, seedHistory, runHistory},
	{"logs", "a service that floods its log, up to 1 GB", 1, []string{appImage}, seedLogs, runLogs},
	{"databases", "what idle databases cost", 1, []string{appImage, dbImage}, seedDatabases, runDatabases},
	{"unreachable", "pages while the second server doesn't answer", 2, []string{appImage}, seedUnreachable, runUnreachable},
	{"large", "back up and restore a database and a volume of --gb each", 1, []string{appImage, dbImage, "alpine:3"}, seedLarge, runLarge},
	{"move", "move a database and a volume of --gb each to another server and back", 2, []string{appImage, dbImage, "alpine:3"}, seedLarge, runMove},
	{"loop", "deploy, stop, start and read in a loop (--minutes); what grows", 1, []string{appImage}, seedLoop, runLoop},
}

// lab is a running server and the settings of this run.
type lab struct {
	*testserver.Server
	services int
	minutes  float64
	gb       int
	ids      []string // seeded services
	projects []string // and their projects, by name
	loud     string   // the service that floods its log
	away     string   // the one on the second server
}

func main() {
	fleet := flag.String("fleet", "", "fleet.sh (run.sh sets it)")
	against := flag.String("against", "", "an older passifyd to compare with")
	rounds := flag.Int("rounds", 3, "how often each build runs the scenario")
	services := flag.Int("services", 100, "how many services to fill the server with")
	cpus := flag.Float64("cpus", 0, "limit the server to this many cores")
	minutes := flag.Float64("minutes", 10, "how long the loop scenario runs")
	gb := flag.Int("gb", 5, "size of the database and of the volume in the large and move scenarios")
	out := flag.String("out", "", "write every number here, as JSON")
	keep := flag.Bool("keep", false, "leave the server running afterwards")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "run.sh [flags] <passifyd> <scenario>\n\nScenarios:")
		for _, s := range scenarios {
			fmt.Fprintf(os.Stderr, "  %-12s %s\n", s.name, s.about)
		}
		fmt.Fprintln(os.Stderr, "\nFlags:")
		flag.PrintDefaults()
	}
	flag.Parse()
	i := slices.IndexFunc(scenarios, func(s scenario) bool { return s.name == flag.Arg(1) })
	if flag.NArg() != 2 || i < 0 {
		flag.Usage()
		os.Exit(2)
	}
	builds := []string{flag.Arg(0)}
	if *against != "" {
		builds = []string{*against, flag.Arg(0)}
	}
	l := &lab{Server: testserver.New(*fleet, "stress", scenarios[i].nodes), services: *services, minutes: *minutes, gb: *gb}
	ok, err := l.measure(scenarios[i], builds, *rounds, *cpus, *out, *keep)
	if err != nil {
		fmt.Fprintln(os.Stderr, "stress:", err)
		if log, e := l.Fleet("logs", "main"); e == nil {
			fmt.Fprintln(os.Stderr, testserver.Tail(log, 3000))
		}
	}
	if *keep {
		fmt.Printf("Kept: FLEET=%s %s env|down\n", l.Name, *fleet)
	} else {
		_, _ = l.Fleet("down")
	}
	if err != nil || !ok {
		os.Exit(1)
	}
}

func (l *lab) measure(sc scenario, builds []string, rounds int, cpus float64, out string, keep bool) (bool, error) {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		<-stop
		if !keep {
			_, _ = l.Fleet("down")
		}
		os.Exit(130)
	}()

	began := time.Now()
	say := func(format string, a ...any) {
		fmt.Printf("▸ %s  (%.0fs)\n", fmt.Sprintf(format, a...), time.Since(began).Seconds())
	}
	names := make([]string, len(builds))
	for i, b := range builds {
		if names[i] = l.version(b); i > 0 && names[i] == names[0] {
			names[0], names[i] = names[0]+" (old)", names[i]+" (new)"
		}
	}
	say("%s: starting %s", sc.name, names[0])
	// The oldest build fills the server, so that every build can read it.
	if err := l.Up(builds[0], sc.images...); err != nil {
		return false, err
	}
	if err := sc.seed(l); err != nil {
		return false, fmt.Errorf("fill the server: %w", err)
	}
	if cpus > 0 { // after filling it, which would take ages
		if err := l.Limit(cpus); err != nil {
			return false, err
		}
	}
	say("filled")
	var rs []result
	at := 0
	for round := range rounds {
		// old new, new old, …: a machine that slowly gets busier or
		// quieter then favours neither.
		order := make([]int, len(builds))
		for i := range order {
			order[i] = i
		}
		if round%2 == 1 {
			slices.Reverse(order)
		}
		for _, b := range order {
			if b != at {
				if _, err := l.Fleet("swap", "main", builds[b]); err != nil {
					return false, err
				}
				if err := l.Connect(); err != nil {
					return false, err
				}
				at = b
			}
			r := result{Build: names[b], Round: round + 1}
			if err := sc.run(l, &r); err != nil {
				return false, fmt.Errorf("%s, round %d: %w", names[b], round+1, err)
			}
			rs = append(rs, r)
			say("round %d of %d, %s", round+1, rounds, names[b])
		}
	}
	fmt.Println()
	old, new := "", names[0]
	if len(names) == 2 {
		old, new = names[0], names[1]
	}
	slower := printTable(os.Stdout, rs, old, new)
	problems := 0
	for _, r := range rs {
		for _, p := range r.Problems {
			if r.Build == new { // the older build is only there to compare with
				problems++
			}
			fmt.Printf("  ✗ %s, round %d: %s\n", r.Build, r.Round, p)
		}
	}
	if out != "" {
		b, _ := json.MarshalIndent(map[string]any{"scenario": sc.name, "services": l.services, "cpus": cpus, "at": began.UTC().Format(time.RFC3339), "runs": rs}, "", "  ")
		if err := os.WriteFile(out, append(b, '\n'), 0o644); err != nil {
			return false, err
		}
	}
	switch {
	case problems > 0 || slower > 0:
		fmt.Printf("\n✗ %d problem(s), %d value(s) slower\n", problems, slower)
	default:
		fmt.Println("\n✓ No problems")
	}
	return problems == 0 && slower == 0, nil
}

func (l *lab) version(bin string) string {
	if v, err := testserver.Run(bin, "version"); err == nil {
		return strings.TrimSpace(v)
	}
	return bin
}
