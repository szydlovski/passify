package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"passify/internal/mcp"
)

// cmdUpdate installs a new passifyd on the server and waits until it runs:
//
//	passify update            the latest release
//	passify update 1.4.1      a release
//	passify update --file F   a passifyd binary from this computer
//	passify update --url U [--sha256 S]
func (a *app) cmdUpdate(ctx context.Context, c *mcp.Client, args []string) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	file := fs.String("file", "", "")
	src := fs.String("url", "", "")
	sum := fs.String("sha256", "", "")
	noWait := fs.Bool("no-wait", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 || (len(pos) == 1 && (*file != "" || *src != "")) || (*file != "" && *src != "") {
		return errors.New("usage: passify update [version] | --file <passifyd> | --url <url> [--sha256 <sum>]")
	}
	var before struct {
		Version string `json:"version"`
	}
	if err := c.JSON(ctx, "GET", "/system", nil, nil, &before); err != nil {
		return err
	}
	var body any = map[string]string{}
	switch {
	case *file != "":
		b, err := os.ReadFile(*file)
		if err != nil {
			return err
		}
		fmt.Fprintf(a.err, "Uploading %s (%s)…\n", *file, sizeText(len(b)))
		body = mcp.RawBody{Data: b, ContentType: "application/octet-stream"}
	case *src != "":
		body = map[string]string{"url": *src, "sha256": *sum}
	case len(pos) == 1:
		body = map[string]string{"release": strings.TrimPrefix(pos[0], "v")}
	}
	var rec struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if err := c.JSON(ctx, "POST", "/system/update", nil, body, &rec); err != nil {
		return err
	}
	fmt.Fprintf(a.err, "Installing Passify %s (was %s); it restarts…\n", rec.To, firstOf(rec.From, before.Version))
	if *noWait {
		return nil
	}
	// The server exits and systemd starts the new binary: wait until it
	// answers again and has recorded how the update ended.
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		time.Sleep(a.poll)
		var now struct {
			Version    string `json:"version"`
			LastUpdate *struct {
				State   string `json:"state"`
				Message string `json:"message"`
			} `json:"lastUpdate"`
		}
		if err := c.JSON(ctx, "GET", "/system", nil, nil, &now); err != nil || now.LastUpdate == nil {
			continue
		}
		switch now.LastUpdate.State {
		case "done":
			fmt.Fprintf(a.out, "Passify %s is running.\n", now.Version)
			return nil
		case "rolled_back":
			return fmt.Errorf("the update didn't start and was rolled back: %s", now.LastUpdate.Message)
		}
	}
	return fmt.Errorf("Passify didn't come back as %s within 3 minutes; check journalctl -u passify on the server", rec.To)
}
