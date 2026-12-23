package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode"

	"passify/internal/changelog"
	"passify/internal/mcp"
)

// cmdUpdate installs a new passifyd on the server and waits until it runs:
//
//	passify update            the latest release
//	passify update 1.4.1      a release
//	passify update --file F   a passifyd binary from this computer
//	passify update --url U [--sha256 S]
//	passify update 1.4.1 --older   go back, although it ignores newer settings
//	passify update --check    only what the latest release would change
//
// It prints what changes: before installing a release, and afterwards for a
// binary, which carries its own notes.
func (a *app) cmdUpdate(ctx context.Context, c *mcp.Client, args []string) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	file := fs.String("file", "", "")
	src := fs.String("url", "", "")
	sum := fs.String("sha256", "", "")
	noWait := fs.Bool("no-wait", false, "")
	check := fs.Bool("check", false, "")
	older := fs.Bool("older", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 || (len(pos) == 1 && (*file != "" || *src != "")) || (*file != "" && *src != "") || (*check && (*file != "" || *src != "")) {
		return errors.New("usage: passify update [version] [--check] | --file <passifyd> | --url <url> [--sha256 <sum>]; --older to go back to an older version")
	}
	var before struct {
		Version string `json:"version"`
	}
	if err := c.JSON(ctx, "GET", "/system", nil, nil, &before); err != nil {
		return err
	}
	fromRelease := *file == "" && *src == ""
	if fromRelease {
		want := ""
		if len(pos) == 1 {
			want = pos[0]
		}
		if err := a.releaseNotes(ctx, c, want, *check); err != nil || *check {
			return err
		}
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
	var q url.Values
	if *older {
		q = url.Values{"older": {"1"}}
	}
	if err := c.JSON(ctx, "POST", "/system/update", q, body, &rec); err != nil {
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
			if !fromRelease {
				a.installedNotes(ctx, c, before.Version)
			}
			return nil
		case "rolled_back":
			return fmt.Errorf("the update didn't start and was rolled back: %s", now.LastUpdate.Message)
		}
	}
	return fmt.Errorf("Passify didn't come back as %s within 3 minutes; check journalctl -u passify on the server", rec.To)
}

type versionNotes struct {
	Version string `json:"version"`
	Notes   string `json:"notes"`
}

// releaseNotes prints what updating to a release changes: every version
// after the running one, up to want ("" is the latest). Only a check fails
// when GitHub can't say; an update goes on without notes.
func (a *app) releaseNotes(ctx context.Context, c *mcp.Client, want string, check bool) error {
	var rel struct {
		Current   string         `json:"current"`
		Latest    string         `json:"latest"`
		Available bool           `json:"available"`
		Notes     string         `json:"notes"`
		Versions  []versionNotes `json:"versions"`
		Error     string         `json:"error"`
	}
	q := url.Values{"fresh": {"1"}}
	if err := c.JSON(ctx, "GET", "/system/release", q, nil, &rel); err != nil {
		if check {
			return err
		}
		return nil
	}
	if check && rel.Error != "" {
		return fmt.Errorf("can't check for updates: %s", rel.Error)
	}
	if len(rel.Versions) == 0 && rel.Available { // a server from before 2.0
		rel.Versions = []versionNotes{{Version: rel.Latest, Notes: rel.Notes}}
	}
	var show []versionNotes
	for _, v := range rel.Versions {
		if want == "" || !changelog.Newer(v.Version, want) {
			show = append(show, v)
		}
	}
	if check {
		switch {
		case !rel.Available:
			fmt.Fprintf(a.out, "Passify %s is up to date.\n", rel.Current)
		case want == "":
			fmt.Fprintf(a.out, "Passify %s is out; this server runs %s.\n\n", rel.Latest, rel.Current)
		case len(show) == 0:
			fmt.Fprintf(a.out, "%s brings nothing new; this server runs %s.\n", strings.TrimPrefix(want, "v"), rel.Current)
		default:
			fmt.Fprintf(a.out, "Updating %s to %s brings:\n\n", rel.Current, strings.TrimPrefix(want, "v"))
		}
	}
	a.printNotes(show)
	return nil
}

// installedNotes prints what a build installed from a file changed.
func (a *app) installedNotes(ctx context.Context, c *mcp.Client, from string) {
	if _, ok := changelog.Number(from); !ok {
		return
	}
	var log struct {
		Versions []versionNotes `json:"versions"`
	}
	if err := c.JSON(ctx, "GET", "/system/changelog", url.Values{"from": {from}}, nil, &log); err == nil && len(log.Versions) > 0 {
		fmt.Fprintln(a.out)
		a.printNotes(log.Versions)
	}
}

// printNotes writes the notes as they are: the Markdown they use reads well
// in a terminal. Control characters are dropped, since the text comes from
// a repository.
func (a *app) printNotes(vs []versionNotes) {
	for _, v := range vs {
		notes := strings.Map(func(r rune) rune {
			if r != '\n' && r != '\t' && unicode.IsControl(r) {
				return -1
			}
			return r
		}, v.Notes)
		if strings.TrimSpace(notes) == "" {
			notes = "No notes were written for this version."
		}
		fmt.Fprintf(a.out, "What's new in %s\n\n%s\n\n", v.Version, strings.TrimSpace(notes))
	}
}
