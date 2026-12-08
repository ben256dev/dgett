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
	"strings"
	"time"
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
	if fi, err := os.Stdin.Stat(); err != nil || fi.Mode()&os.ModeCharDevice != 0 {
		return false
	}
	var lines [][]string
	sc := bufio.NewScanner(io.LimitReader(os.Stdin, 1<<20))
	for sc.Scan() {
		if f := strings.Fields(sc.Text()); len(f) > 0 {
			lines = append(lines, f)
		}
	}
	if len(lines) == 0 {
		return false
	}
	for _, f := range lines {
		if !(f[0] == "null" && len(f) == 3) && !(f[0] == "help" && len(f) == 1) {
			say("plumbing.unknown", "cmd", strings.Join(f, " "))
			exit(2)
		}
	}
	for _, f := range lines {
		if f[0] == "help" {
			sayOut("plumbing.usage")
			continue
		}
		resp := request(Request{Cmd: "null", App: f[1], Branch: f[2]})
		fmt.Println("null", rmTarget(resp.Deploys[0]))
	}
	return true
}
