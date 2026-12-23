package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// killUpdate updates passifyd to the same build and kills it around the
// moment one binary takes the other's place, and while the new one starts.
// The swap itself takes microseconds, so strace does those kills, as the
// system call begins.
func killUpdate(l *lab) error {
	if err := l.project(); err != nil {
		return err
	}
	id, err := l.create("web", web("web.faults.test", "here."))
	if err != nil {
		return err
	}
	bin, err := os.ReadFile(l.bin)
	if err != nil {
		return err
	}
	update := func() error {
		req, err := http.NewRequest("POST", l.URL+"/api/v1/system/update", bytes.NewReader(bin))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+l.Token)
		req.Header.Set("Content-Type", "application/octet-stream")
		res, err := l.HTTP.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if b, _ := io.ReadAll(res.Body); res.StatusCode != 202 {
			return fmt.Errorf("the update answers %d %s", res.StatusCode, b)
		}
		return nil
	}
	settled := func(when string) error {
		if !l.back(when) {
			out, _ := l.Sh("main", "ls /opt/passify; tail -2 /opt/passify/log")
			l.say("  there is: %s", strings.Join(strings.Fields(out), " "))
			// Put it back by hand, so the other moments are tried too.
			if _, err := l.Sh("main", "cd /opt/passify && [ -e passifyd ] || cp passifyd.prev passifyd"); err != nil {
				return err
			}
			if !l.back(when + ", with the binary put back by hand") {
				return fmt.Errorf("Passify doesn't start again")
			}
		}
		l.serves(when, id, 15*time.Second, l.says("web.faults.test", "here."))
		return nil
	}

	if err := update(); err != nil {
		return err
	}
	time.Sleep(time.Second)
	if err := settled("an undisturbed update"); err != nil {
		return err
	}

	if _, err := exec.LookPath("strace"); err != nil {
		return fmt.Errorf("the swap itself can't be tried without strace: %w", err)
	} else {
		// However many steps the swap has: killed at each, until an update
		// gets through because there is no further one.
		for n := 1; ; n++ {
			when := fmt.Sprintf("update, killed at step %d of the swap", n)
			pid, err := l.pid()
			if err != nil {
				return err
			}
			trace := exec.Command("strace", "-f", "-qq", "-o", "/dev/null", "-p", strconv.Itoa(pid),
				"-P", "/opt/passify/passifyd", "-e", "trace=link,linkat,rename,renameat,renameat2",
				"-e", fmt.Sprintf("inject=link,linkat,rename,renameat,renameat2:error=EINTR:signal=KILL:when=%d", n))
			if err := trace.Start(); err != nil {
				return err
			}
			time.Sleep(time.Second) // it attaches to every thread
			err = update()
			_ = trace.Process.Signal(syscall.SIGTERM)
			_ = trace.Wait()
			if err == nil && n > 1 {
				l.say("update: killed at %d steps of the swap", n-1)
				time.Sleep(time.Second)
				if err := settled("an update after those"); err != nil {
					return err
				}
				break
			}
			l.kills++
			if now, _ := l.pid(); err == nil || strings.Contains(err.Error(), "the update answers") || now == pid {
				return fmt.Errorf("%s: nothing was killed (%v)", when, err)
			}
			if err := settled(when); err != nil {
				return err
			}
		}
	}

	for _, after := range []time.Duration{0, 100 * time.Millisecond, 400 * time.Millisecond, time.Second} {
		when := fmt.Sprintf("update, killed %dms after the new version started", after.Milliseconds())
		old, err := l.pid()
		if err != nil {
			return err
		}
		if err := update(); err != nil {
			l.problem("before %s: %v", when, err)
			return nil
		}
		if err := within(20*time.Second, func() error {
			if now, err := l.pid(); err != nil || now == old {
				return fmt.Errorf("the new version doesn't start (%v)", err)
			}
			return nil
		}); err != nil {
			l.problem("%s: %v", when, err)
			return nil
		}
		time.Sleep(after)
		if err := l.kill(); err != nil {
			return err
		}
		if err := settled(when); err != nil {
			return err
		}
	}
	return nil
}
