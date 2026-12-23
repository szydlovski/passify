package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// killBucket kills passifyd while shared buckets are made, stopped, started
// and deleted. A bucket next to them serves its files all along.
func killBucket(l *lab) error {
	if err := l.project(); err != nil {
		return err
	}
	bucket := map[string]any{"kind": "bucket", "bucket": map[string]any{"shared": true}}
	files, err := l.create("files", bucket)
	if err != nil {
		return err
	}
	spec := web("web.faults.test", "here.")
	spec["env"] = map[string]string{"TEXT": "here.", "EP": "${{files.endpoint}}", "B": "${{files.bucket}}", "K": "${{files.accessKeyId}}", "S": "${{files.secretAccessKey}}", "R": "${{files.region}}"}
	client, err := l.create("client", spec)
	if err != nil {
		return err
	}
	const curl = `curl -sf -m 10 --user "$K:$S" --aws-sigv4 "aws:amz:$R:s3" "$EP/$B/kept.txt"`
	if err := within(20*time.Second, func() error { return l.inApp(client, `echo kept > /tmp/f; `+curl+` -T /tmp/f`) }); err != nil {
		return fmt.Errorf("the bucket can't be written to: %w", err)
	}
	kept := func() error { return l.inApp(client, curl+` | grep -q kept`) }

	// each kills start at every moment, on a service of its own.
	each := func(what string, make func(name string) (string, error), start func(id string) (string, error), after func(when, id string) error) error {
		id, err := make("extra")
		if err != nil {
			return err
		}
		ms, err := l.moments(id, func() (string, error) { return start(id) })
		if err != nil {
			return fmt.Errorf("%s, undisturbed: %w", what, err)
		}
		if err := after(what+", undisturbed", id); err != nil {
			return err
		}
		for i, m := range ms {
			when := what + ", killed " + m.String()
			if id, err = make(fmt.Sprintf("extra-%d", i)); err != nil {
				return fmt.Errorf("%s: %w", when, err)
			}
			op, err := l.killAt(id, m, func() (string, error) { return start(id) })
			if err != nil {
				return err
			}
			if !l.back(when) {
				return fmt.Errorf("Passify doesn't start again")
			}
			l.ended(when, op)
			if err := within(20*time.Second, kept); err != nil {
				l.problem("%s: the bucket next to it: %v", when, err)
			}
			if err := after(when, id); err != nil {
				return err
			}
		}
		l.say("%s: killed at %d moments", what, len(ms))
		return nil
	}
	saved := func(name string) (string, error) {
		var a struct {
			ID      string
			Service struct{ ID string }
		}
		err := l.API("POST", "/services", map[string]any{"project": project, "name": name, "spec": bucket}, &a)
		if a.ID == "" {
			a.ID = a.Service.ID
		}
		return a.ID, err
	}
	remove := func(when, id string) {
		op, err := l.begin("DELETE", "/services/"+id+"?purge=1", nil)
		if err == nil {
			_, err = l.Follow(op, time.Minute)
		}
		if err != nil {
			l.problem("%s: deleting it fails: %v", when, err)
		}
	}
	if err := each("bucket deploy", saved, func(id string) (string, error) { return l.deployOp(id)() }, func(when, id string) error {
		if err := within(45*time.Second, func() error { return l.Deploy(id) }); err != nil {
			l.problem("%s: the next deploy fails: %v", when, err)
		}
		remove(when, id)
		return nil
	}); err != nil {
		return err
	}
	if err := each("bucket delete", func(name string) (string, error) { return l.create(name, bucket) },
		func(id string) (string, error) { return l.begin("DELETE", "/services/"+id+"?purge=1", nil) }, func(when, id string) error {
			if _, err := l.status(id); err == nil {
				remove(when, id)
			} else if !strings.Contains(err.Error(), ": 404") {
				l.problem("%s: %v", when, err)
			}
			return nil
		}); err != nil {
		return err
	}
	for _, what := range []string{"stop", "start"} {
		if err := l.killEverywhere("bucket "+what, files, func(int) error {
			if what == "stop" {
				return nil
			}
			op, err := l.begin("POST", "/services/"+files+"/stop", map[string]any{})
			if err == nil {
				_, err = l.Follow(op, time.Minute)
			}
			return err
		}, func() (string, error) { return l.begin("POST", "/services/"+files+"/"+what, map[string]any{}) }, func(when string) error {
			if err := within(20*time.Second, func() error {
				s, err := l.status(files)
				if err != nil {
					return err
				}
				if err := kept(); (s.Status.State == "running") != (err == nil) {
					return fmt.Errorf("Passify shows it as %s, and reading a file gives: %v", s.Status.State, err)
				}
				return nil
			}); err != nil {
				l.problem("%s: %v", when, err)
			}
			if err := within(45*time.Second, func() error { return l.Deploy(files) }); err != nil {
				l.problem("%s: the next deploy fails: %v", when, err)
			}
			if err := within(20*time.Second, kept); err != nil {
				l.problem("%s, then deployed: %v", when, err)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	var st struct{ Kept []json.RawMessage }
	if err := l.API("GET", "/system/shared-storage", nil, &st); err != nil {
		return err
	}
	if len(st.Kept) > 0 {
		l.problem("%d buckets are left on the shared server, though each was deleted with its files: %s", len(st.Kept), st.Kept[0])
	}
	return nil
}
