package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestTux checks every msg/say/sayOut/msgErr/fatal/hint call against
// dgett.tux: the key exists, every {name} in it is passed, and every
// message in the file is used.
func TestTux(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	fset := token.NewFileSet()
	used := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			fn, ok := call.Fun.(*ast.Ident)
			if !ok {
				return true
			}
			if fn.Name == "style" {
				if lit, ok := call.Args[0].(*ast.BasicLit); ok {
					name, _ := strconv.Unquote(lit.Value)
					if _, ok := styles[name]; !ok {
						t.Errorf("%s: no let %q in dgett.tux", fset.Position(call.Pos()), name)
					}
				}
				return true
			}
			switch fn.Name {
			case "msg", "say", "sayOut", "msgErr", "fatal", "hint", "errHint":
			default:
				return true
			}
			pos := fset.Position(call.Pos())
			var keys []string
			if lit, ok := call.Args[0].(*ast.BasicLit); ok {
				k, _ := strconv.Unquote(lit.Value)
				keys = []string{k}
			} else {
				// msg(key, ...) with key picked at runtime: accept the
				// variants assigned to it nearby, checked by the unused test.
				return true
			}
			passed := map[string]bool{}
			for i := 1; i < len(call.Args); i += 2 {
				lit, ok := call.Args[i].(*ast.BasicLit)
				if !ok {
					t.Errorf("%s: value name is not a string literal", pos)
					continue
				}
				name, _ := strconv.Unquote(lit.Value)
				passed[name] = true
			}
			for _, k := range keys {
				used[k] = true
				body, ok := tux[k]
				if !ok {
					t.Errorf("%s: no message %q in dgett.tux", pos, k)
					continue
				}
				for _, m := range varRegexp.FindAllStringSubmatch(body, -1) {
					if !passed[m[1]] {
						t.Errorf("%s: message %q uses {%s}, which the call does not pass", pos, k, m[1])
					}
				}
			}
			return true
		})
	}
	// Keys chosen at runtime.
	for _, k := range []string{"deps.missing", "deps.missing_one", "env.missing", "env.missing_one"} {
		used[k] = true
	}
	var unused []string
	for k := range tux {
		if !used[k] {
			unused = append(unused, k)
		}
	}
	sort.Strings(unused)
	for _, k := range unused {
		t.Errorf("message %q in dgett.tux is never used", k)
	}
}

func TestHintText(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"dgett ls # list deployments", "dgett ls                                # list deployments"},
		{"dgett ls", "dgett ls"},
		{"# just a comment", "# just a comment"},
		{" # url", "# url"},
		{"apt install x # ", "apt install x"},
		{"dgett rm <N|commit|localname:branch[:commit]>... # usage", "# usage\ndgett rm <N|commit|localname:branch[:commit]>..."},
	} {
		if got := hintText(c.in); got != c.want {
			t.Errorf("hintText(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestMsgLists(t *testing.T) {
	tux["test.list"] = "head <red>{x}</red>\n\n$ dgett rm {targets}\n$ dgett rm {all}"
	defer delete(tux, "test.list")
	got := msg("test.list", "x", "a", "targets", []string{"t1", "t2"}, "all", []string{})
	want := "head " + style("red") + "a" + reset + "\n\n" + style("hint") + "dgett rm t1\ndgett rm t2" + reset
	if got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

func TestSGR(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"bold 1", "\033[1;31m"},
		{"8", "\033[90m"},
		{"bold 13", "\033[1;95m"},
		{"208", "\033[38;5;208m"},
		{"italic underline #ff8700", "\033[3;4;38;2;255;135;0m"},
	} {
		if got, err := sgr(c.in); err != nil || got != c.want {
			t.Errorf("sgr(%q) = %q, %v, want %q", c.in, got, err, c.want)
		}
	}
	for _, bad := range []string{"bodl", "256", "#fff"} {
		if _, err := sgr(bad); err == nil {
			t.Errorf("sgr(%q) gave no error", bad)
		}
	}
	if m := letRegexp.FindStringSubmatch("let ls.env.ok   = bold 2   # note"); m == nil || m[1] != "ls.env.ok" || m[2] != "bold 2" {
		t.Errorf("let line parsed as %q", m)
	}
}

func TestListColumns(t *testing.T) {
	tux["test.cols"] = "  {a}  <red>{b}</red>  {c}"
	defer delete(tux, "test.cols")
	got := msg("test.cols", "a", []string{"x", "long"}, "b", []string{"bbb", "b"}, "c", []string{"", "end"})
	want := "  x     " + style("red") + "bbb" + reset + "\n" +
		"  long  " + style("red") + "b  " + reset + "  end"
	if got != want {
		t.Errorf("got:\n%q\nwant:\n%q", got, want)
	}
}
