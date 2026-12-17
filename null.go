package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

var nullNameRegexp = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

func nullDeploy(app, branch string) Response {
	if !nullNameRegexp.MatchString(app) || !nullNameRegexp.MatchString(branch) {
		return Response{Error: msg("plumbing.bad_null", "app", app, "branch", branch)}
	}
	b := make([]byte, 20)
	rand.Read(b)
	commit := hex.EncodeToString(b)
	sock := filepath.Join(runDir, "null-"+commit[:12]+".sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return Response{Error: msg("plumbing.null_socket", "err", err)}
	}
	d := &Deploy{
		Commit:  commit,
		Branch:  branch,
		App:     app,
		Null:    true,
		Started: time.Now(),
		Socket:  sock,
		done:    make(chan struct{}),
		ln:      ln,
	}
	mu.Lock()
	deploys[commit] = d
	mu.Unlock()
	return Response{OK: true, Deploys: []Deploy{*d}}
}

// plumbing runs commands piped into dgett, one per line, and reports
// whether there were any.
func plumbing() bool {
	lines := stdinLines()
	if len(lines) == 0 {
		return false
	}
	for _, f := range lines {
		if f[0] == "ntfy" && len(f) == 1 {
			say("plumbing.ntfy_alone")
			exit(2)
		}
		ok := (f[0] == "null" && len(f) == 3) || (f[0] == "help" && len(f) == 1) ||
			(f[0] == "ux-variable" && len(f) == 2) || f[0] == "ux-message" && len(f) >= 2
		if !ok {
			say("plumbing.unknown", "cmd", strings.Join(f, " "))
			exit(2)
		}
	}
	for _, f := range lines {
		if f[0] != "ux-variable" && f[0] != "ux-message" {
			resetConfirm()
			break
		}
	}
	for _, f := range lines {
		switch f[0] {
		case "help":
			sayOut("plumbing.usage")
			continue
		case "ux-variable":
			uxVariable(f[1])
			continue
		case "ux-message":
			uxMessage(f[1], f[2:])
			continue
		}
		resp := request(Request{Cmd: "null", App: f[1], Branch: f[2]})
		fmt.Println("null", rmTarget(resp.Deploys[0]))
	}
	return true
}

// stdinText is the non-blank lines piped into dgett, read once so a hint can
// repeat them after they've been parsed. A terminal on stdin is no plumbing.
var stdinText = sync.OnceValue(func() []string {
	if fi, err := os.Stdin.Stat(); err != nil || fi.Mode()&os.ModeCharDevice != 0 {
		return nil
	}
	var lines []string
	sc := bufio.NewScanner(io.LimitReader(os.Stdin, 1<<20))
	for sc.Scan() {
		if len(splitLine(sc.Text())) > 0 {
			lines = append(lines, sc.Text())
		}
	}
	return lines
})

// stdinLines splits piped stdin into plumbing lines, skipping blank ones.
func stdinLines() [][]string {
	var lines [][]string
	for _, l := range stdinText() {
		lines = append(lines, splitLine(l))
	}
	return lines
}

// pipeHint is what to put before "dgett" in a suggested command so it gets
// the same stdin, like "echo ntfy | ", or "" when nothing was piped.
func pipeHint() string {
	lines := stdinText()
	switch len(lines) {
	case 0:
		return ""
	case 1:
		l := lines[0]
		if f := strings.Fields(l); strings.Join(f, " ") == l {
			return "echo " + strings.Join(quoteAll(f), " ") + " | "
		}
		return "echo " + shellQuote(l) + " | "
	}
	return `printf '%s\n' ` + strings.Join(quoteAll(lines), " ") + " | "
}

// uxVariable prints the escape sequence of a let in dgett.tux.
func uxVariable(name string) {
	code, ok := styles[name]
	if !ok {
		fatal("plumbing.no_ux_variable", "name", name)
	}
	fmt.Println(code)
}

// uxMessage prints a dgett.tux message rendered with name=value pairs,
// as dgett would show it. A value in double quotes is a Go string literal,
// so it can hold spaces and escapes like \n. A name given more than once
// is a list, which repeats its line once per value.
func uxMessage(key string, pairs []string) {
	if _, ok := tux[key]; !ok {
		fatal("plumbing.no_ux_message", "key", key)
	}
	var names []string
	values := map[string][]string{}
	for _, p := range pairs {
		name, value, ok := strings.Cut(p, "=")
		if ok && strings.HasPrefix(value, `"`) {
			value, ok = unquote(value)
		}
		if !ok || name == "" {
			fatal("plumbing.bad_ux_pair", "pair", p)
		}
		if _, seen := values[name]; !seen {
			names = append(names, name)
		}
		values[name] = append(values[name], value)
	}
	var kv []any
	for _, name := range names {
		if v := values[name]; len(v) == 1 {
			kv = append(kv, name, v[0])
		} else {
			kv = append(kv, name, v)
		}
	}
	fmt.Println(msg(key, kv...))
}

func unquote(s string) (string, bool) {
	v, err := strconv.Unquote(s)
	return v, err == nil
}

// splitLine splits a plumbing line on spaces, except inside double quotes,
// which are kept for uxMessage to unquote.
func splitLine(line string) []string {
	var out []string
	var cur strings.Builder
	in, esc, started := false, false, false
	for _, r := range line {
		switch {
		case esc:
			esc = false
		case in && r == '\\':
			esc = true
		case r == '"':
			in = !in
		case !in && unicode.IsSpace(r):
			if started {
				out = append(out, cur.String())
				cur.Reset()
				started = false
			}
			continue
		}
		cur.WriteRune(r)
		started = true
	}
	if started {
		out = append(out, cur.String())
	}
	return out
}
