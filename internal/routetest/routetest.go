// Package routetest lists the routes the API registers by reading its source,
// so tests cover a new route the day it is added. Only tests import it.
package routetest

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Route is one registration.
type Route struct {
	Method, Path string
	// SignedIn: registered with h(…), so it goes through Server.auth.
	SignedIn bool
	// Pattern as registered: "GET /api/v1/x", or the source expression when
	// it isn't a plain string.
	Pattern string
	// Pos is file:line, for messages.
	Pos string
}

var pattern = regexp.MustCompile(`^([A-Z]+) (/.*)$`)

// All returns every registration in the non-test files of dir: h("…", …),
// open("…", …) and calls of a mux's Handle or HandleFunc.
func All(t testing.TB, dir string) []Route {
	t.Helper()
	fset := token.NewFileSet()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var out []Route
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}
			signedIn := false
			switch fn := call.Fun.(type) {
			case *ast.Ident:
				if fn.Name != "h" && fn.Name != "open" {
					return true
				}
				signedIn = fn.Name == "h"
			case *ast.SelectorExpr:
				if fn.Sel.Name != "Handle" && fn.Sel.Name != "HandleFunc" {
					return true
				}
			default:
				return true
			}
			r := Route{SignedIn: signedIn, Pos: fset.Position(call.Pos()).String()}
			if lit, ok := call.Args[0].(*ast.BasicLit); ok {
				r.Pattern, _ = strconv.Unquote(lit.Value)
			} else {
				var b bytes.Buffer
				_ = printer.Fprint(&b, fset, call.Args[0])
				r.Pattern = b.String()
			}
			if m := pattern.FindStringSubmatch(r.Pattern); m != nil {
				r.Method, r.Path = m[1], m[2]
			} else if signedIn {
				t.Fatalf("%s: h(%s): write the method and path as one string, so the security tests can read it", r.Pos, r.Pattern)
			}
			out = append(out, r)
			return true
		})
	}
	return out
}

// SignedIn returns the routes that need a signed-in caller, and fails when
// there are fewer than atLeast: then this package no longer finds them.
func SignedIn(t testing.TB, dir string, atLeast int) []Route {
	t.Helper()
	var out []Route
	for _, r := range All(t, dir) {
		if r.SignedIn {
			out = append(out, r)
		}
	}
	if len(out) < atLeast {
		t.Fatalf("found only %d signed-in routes in %s, want at least %d; did the registration style change?", len(out), dir, atLeast)
	}
	return out
}
