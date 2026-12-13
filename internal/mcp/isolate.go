package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime/debug"
	"runtime/metrics"
	"strings"
	"sync"
	"time"
)

// Scripts that run inside passifyd (the MCP server it serves over HTTP)
// run in a child process with a memory cap, so a script that allocates
// without end stops itself, not the daemon. The child has no token and no
// network of its own: every API call it makes comes back here as a
// request, and this process makes it with the caller's token.

// ScriptChildArg is the argument passifyd runs a script child with.
const ScriptChildArg = "__run-script"

// scriptMemory caps a script child's heap; scriptDataLimit is the hard
// limit the kernel enforces on it (RLIMIT_DATA), with room for the Go
// runtime itself.
const (
	scriptMemory    = 256 << 20
	scriptDataLimit = 768 << 20
)

// scriptSlots bounds how many scripts run at once, so several capped
// children still can't add up to the server's memory.
var scriptSlots = make(chan struct{}, 2)

// scriptCommand starts a child; tests point it at their own binary.
var scriptCommand = func(ctx context.Context) (*exec.Cmd, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return exec.CommandContext(ctx, exe, ScriptChildArg), nil
}

// childMsg is one line between the parent and a script child.
type childMsg struct {
	// parent → child: the job, then answers.
	Job *scriptJob   `json:"job,omitempty"`
	Res *childAnswer `json:"res,omitempty"`
	// child → parent: requests, then the result.
	Req  *childRequest `json:"req,omitempty"`
	Done *ScriptResult `json:"done,omitempty"`
}

type scriptJob struct {
	In      scriptIn      `json:"in"`
	MaxWait time.Duration `json:"maxWait"`
}

type childRequest struct {
	Method      string `json:"method"`
	Path        string `json:"path"`
	Query       string `json:"query,omitempty"`
	ContentType string `json:"contentType,omitempty"`
	Body        []byte `json:"body,omitempty"`
}

type childAnswer struct {
	Status      int    `json:"status"`
	ContentType string `json:"contentType,omitempty"`
	Body        []byte `json:"body,omitempty"`
	Error       string `json:"error,omitempty"`
}

// runIsolated runs a script in a child process and answers its API calls.
func (t *tools) runIsolated(ctx context.Context, in scriptIn) (ScriptResult, error) {
	select {
	case scriptSlots <- struct{}{}:
	case <-ctx.Done():
		return ScriptResult{}, ctx.Err()
	}
	defer func() { <-scriptSlots }()

	limit := scriptMaxTimeout + 30*time.Second
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd, err := scriptCommand(ctx)
	if err != nil {
		return ScriptResult{}, err
	}
	// Nothing of passifyd's environment (tokens, keys) goes along.
	cmd.Env = append(scriptChildEnv(cmd.Env), "PATH="+os.Getenv("PATH"))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return ScriptResult{}, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return ScriptResult{}, err
	}
	if err := cmd.Start(); err != nil {
		return ScriptResult{}, err
	}
	waited := false
	defer func() {
		if !waited {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	enc := json.NewEncoder(stdin)
	if err := enc.Encode(childMsg{Job: &scriptJob{In: in, MaxWait: t.maxWait}}); err != nil {
		return ScriptResult{}, err
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64<<10), 64<<20)
	for sc.Scan() {
		var m childMsg
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			return ScriptResult{}, fmt.Errorf("script runner: %w", err)
		}
		switch {
		case m.Done != nil:
			return *m.Done, nil
		case m.Req != nil:
			if err := enc.Encode(childMsg{Res: t.answer(ctx, m.Req)}); err != nil {
				return ScriptResult{}, err
			}
		}
	}
	// The child is gone or going; reap it so stderr is complete and no
	// longer written to before reading it.
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	waited = true
	if ctx.Err() != nil {
		return ScriptResult{Error: "time limit reached"}, nil
	}
	if outOfMemory(stderr.String()) {
		return ScriptResult{Error: fmt.Sprintf("the script used more than %d MB of memory and was stopped", scriptMemory>>20)}, nil
	}
	return ScriptResult{Error: "the script stopped unexpectedly: " + lastLines(stderr.String(), 3)}, nil
}

// outOfMemory reads a child's last words: the Go runtime's, the kernel
// refusing memory (ENOMEM, errno 12), or the race detector's own
// allocator failing under the same limit.
func outOfMemory(stderr string) bool {
	for _, s := range []string{"out of memory", "cannot allocate memory", "failed to allocate", "errno: 12"} {
		if strings.Contains(stderr, s) {
			return true
		}
	}
	return false
}

// scriptChildEnv keeps a test's own markers (PASSIFY_SCRIPT_CHILD) and
// nothing else.
func scriptChildEnv(env []string) []string {
	var out []string
	for _, kv := range env {
		if strings.HasPrefix(kv, "PASSIFY_SCRIPT_CHILD=") {
			out = append(out, kv)
		}
	}
	return out
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}

// answer makes one of the child's API calls with this process's client.
func (t *tools) answer(ctx context.Context, r *childRequest) *childAnswer {
	q, _ := url.ParseQuery(r.Query)
	var body any
	if r.Body != nil {
		body = RawBody{Data: r.Body, ContentType: r.ContentType}
	}
	res, err := t.c.Do(ctx, r.Method, r.Path, q, body)
	if err != nil {
		return &childAnswer{Error: err.Error()}
	}
	return &childAnswer{Status: res.Status, ContentType: res.ContentType, Body: res.Body}
}

// ServeScriptChild is the child: it reads a job from stdin, runs it with
// a capped heap, sends each API call to the parent and the result last.
func ServeScriptChild() {
	limitData(scriptDataLimit)
	debug.SetMemoryLimit(scriptMemory)
	dec := json.NewDecoder(bufio.NewReader(os.Stdin))
	out := json.NewEncoder(os.Stdout)
	var first childMsg
	if err := dec.Decode(&first); err != nil || first.Job == nil {
		fmt.Fprintln(os.Stderr, "script runner: no job")
		os.Exit(2)
	}
	pt := &pipeTransport{enc: out, dec: dec}
	t := &tools{c: &Client{BaseURL: "http://parent", HTTP: &http.Client{Transport: pt}}, poll: time.Second, maxWait: first.Job.MaxWait}
	stop := make(chan struct{})
	go watchHeap(stop)
	res, err := t.run(context.Background(), first.Job.In)
	close(stop)
	if err != nil {
		res.Error = err.Error()
	}
	pt.mu.Lock()
	_ = out.Encode(childMsg{Done: &res})
	pt.mu.Unlock()
}

// watchHeap stops the child as soon as its heap passes the cap, without
// waiting for the kernel to refuse memory.
func watchHeap(stop chan struct{}) {
	t := time.NewTicker(20 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			if heapInUse() > scriptMemory {
				fmt.Fprintln(os.Stderr, "fatal error: out of memory (script heap cap)")
				os.Exit(3)
			}
		}
	}
}

// pipeTransport sends the child's HTTP requests to the parent.
type pipeTransport struct {
	mu  sync.Mutex
	enc *json.Encoder
	dec *json.Decoder
}

func (p *pipeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		b, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		body = b
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.enc.Encode(childMsg{Req: &childRequest{Method: req.Method, Path: req.URL.Path, Query: req.URL.RawQuery,
		ContentType: req.Header.Get("Content-Type"), Body: body}}); err != nil {
		return nil, err
	}
	var m childMsg
	if err := p.dec.Decode(&m); err != nil {
		return nil, err
	}
	if m.Res == nil {
		return nil, errors.New("script runner: no answer")
	}
	if m.Res.Error != "" {
		return nil, errors.New(m.Res.Error)
	}
	h := http.Header{}
	if m.Res.ContentType != "" {
		h.Set("Content-Type", m.Res.ContentType)
	}
	return &http.Response{StatusCode: m.Res.Status, Status: http.StatusText(m.Res.Status), Header: h,
		Body: io.NopCloser(bytes.NewReader(m.Res.Body)), Request: req}, nil
}

// heapInUse is the bytes of live and not yet swept heap objects.
func heapInUse() uint64 {
	s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(s)
	return s[0].Value.Uint64()
}
