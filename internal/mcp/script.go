package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dop251/goja"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"passify/internal/catalog"
)

// run_script ("code mode"): one short JavaScript program instead of dozens
// of tool calls. It runs in goja, an interpreter with no file system,
// network or timers; its only way out is the api object, which calls the
// same operations as call_operation, with the same redaction.

const (
	scriptDefaultTimeout = 60 * time.Second
	scriptMaxTimeout     = 10 * time.Minute
	scriptMaxCalls       = 500
	scriptMaxOutput      = 256 << 10
)

type scriptIn struct {
	Script           string `json:"script" jsonschema:"JavaScript (ES2020, synchronous). Use api.call(name, args, body), api.find(query), api.wait(operation), console.log(...); return a value to get it back"`
	TimeoutSeconds   int    `json:"timeoutSeconds,omitempty" jsonschema:"time limit, default 60, max 600"`
	AllowDestructive bool   `json:"allowDestructive,omitempty" jsonschema:"let the script run destructive operations; only once the user agreed to exactly that"`
}

// ScriptResult is what a script gave back.
type ScriptResult struct {
	Result any      `json:"result,omitempty"`
	Log    []string `json:"log,omitempty"`
	Calls  int      `json:"calls"`
	Error  string   `json:"error,omitempty"`
}

// RunScript runs a script against the API through c: the CLI's
// "passify run". Answers are redacted as they are for agents.
func RunScript(ctx context.Context, c *Client, script string, timeoutSeconds int, allowDestructive bool) (ScriptResult, error) {
	t := &tools{c: c, poll: time.Second}
	return t.run(ctx, scriptIn{Script: script, TimeoutSeconds: timeoutSeconds, AllowDestructive: allowDestructive})
}

func (t *tools) runScript(ctx context.Context, _ *sdk.CallToolRequest, in scriptIn) (*sdk.CallToolResult, any, error) {
	if strings.TrimSpace(in.Script) == "" {
		return nil, nil, errors.New("script is required")
	}
	run := t.run
	if t.isolate {
		run = t.runIsolated
	}
	out, err := run(ctx, in)
	if err != nil {
		return nil, nil, err
	}
	res, _, err := jsonResult(out)
	if err == nil && out.Error != "" {
		res.IsError = true
	}
	return res, nil, err
}

// run executes a script and reports its result, log and error. A script's
// own failure is part of the answer, not a Go error.
func (t *tools) run(ctx context.Context, in scriptIn) (ScriptResult, error) {
	limit := scriptDefaultTimeout
	if in.TimeoutSeconds > 0 {
		limit = min(time.Duration(in.TimeoutSeconds)*time.Second, scriptMaxTimeout)
	}
	if t.maxWait > 0 && t.maxWait < time.Minute {
		// Over HTTP the client stops listening after about a minute; a
		// script's api.wait returns early with progress instead.
		limit = min(limit, t.maxWait+10*time.Second)
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	vm := goja.New()
	vm.SetFieldNameMapper(goja.TagFieldNameMapper("json", true))
	var out ScriptResult
	size := 0
	logf := func(call goja.FunctionCall) goja.Value {
		parts := make([]string, 0, len(call.Arguments))
		for _, a := range call.Arguments {
			parts = append(parts, show(vm, a))
		}
		line := strings.Join(parts, " ")
		if size += len(line); size <= scriptMaxOutput {
			out.Log = append(out.Log, line)
		}
		return goja.Undefined()
	}
	console := vm.NewObject()
	_ = console.Set("log", logf)
	_ = console.Set("error", logf)
	_ = vm.Set("console", console)
	_ = vm.Set("print", logf)

	throw := func(err error) { panic(vm.NewGoError(err)) }
	count := func() {
		out.Calls++
		if out.Calls > scriptMaxCalls {
			throw(fmt.Errorf("more than %d API calls; split the work", scriptMaxCalls))
		}
		if ctx.Err() != nil {
			throw(errors.New("time limit reached"))
		}
	}
	api := vm.NewObject()
	_ = api.Set("call", func(name string, args map[string]any, body goja.Value) any {
		count()
		var b any
		if body != nil && !goja.IsUndefined(body) && !goja.IsNull(body) {
			b = body.Export()
		}
		res, err := t.invoke(ctx, name, args, b, in.AllowDestructive)
		if err != nil {
			throw(err)
		}
		return res.value()
	})
	_ = api.Set("find", func(q string) any {
		var ops []opView
		for _, r := range catalog.Search(q) {
			ops = append(ops, viewOf(r))
		}
		return toPlain(ops)
	})
	_ = api.Set("wait", func(op goja.Value, timeoutSeconds int) any {
		count()
		var id string
		switch v := op.Export().(type) {
		case string:
			id = v
		case map[string]any:
			id = str(v, "id")
		}
		if id == "" {
			throw(errors.New("api.wait needs an operation or its id"))
		}
		var cur map[string]any
		if err := t.c.JSON(ctx, "GET", "/operations/"+esc(id), nil, nil, &cur); err != nil {
			throw(err)
		}
		done, err := t.follow(ctx, cur, waitOpts{Wait: true, TimeoutSeconds: timeoutSeconds}, 20)
		if err != nil {
			throw(err)
		}
		return Redact(toPlain(done))
	})
	_ = vm.Set("api", api)

	stop := context.AfterFunc(ctx, func() { vm.Interrupt("time limit reached") })
	defer stop()

	v, err := vm.RunScript("script.js", "(function(){\n"+in.Script+"\n})()")
	if err != nil {
		var ex *goja.Exception
		var ie *goja.InterruptedError
		switch {
		case errors.As(err, &ie):
			out.Error = fmt.Sprint(ie.Value())
		case errors.As(err, &ex):
			out.Error = ex.Error()
		default:
			out.Error = err.Error()
		}
		return out, nil
	}
	if v != nil && !goja.IsUndefined(v) && !goja.IsNull(v) {
		out.Result = Redact(toPlain(v.Export()))
	}
	return out, nil
}

// toPlain turns Go and goja values into JSON-shaped ones.
func toPlain(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

func show(vm *goja.Runtime, v goja.Value) string {
	if v == nil || goja.IsUndefined(v) {
		return "undefined"
	}
	switch v.Export().(type) {
	case string, int64, float64, bool:
		return v.String()
	}
	b, err := json.Marshal(v.Export())
	if err != nil {
		return v.String()
	}
	return string(b)
}
