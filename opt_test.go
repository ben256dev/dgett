package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// optConn runs an option of a stand-in deployment behind a real socket.
func optConn(t *testing.T, run string, args ...string) (net.Conn, *bufio.Reader, Response) {
	t.Helper()
	dir := t.TempDir()
	id := strings.Repeat("a", 40)
	mu.Lock()
	deploys[id] = &Deploy{Commit: id, App: "dog", Options: map[string]Option{"get": {Run: run}},
		rt: runtime{dir: dir, env: append(os.Environ(), "DGETT_DATA=/some/data")}}
	mu.Unlock()
	t.Cleanup(func() { mu.Lock(); delete(deploys, id); mu.Unlock() })
	ln, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		handle(c)
	}()
	conn, err := net.Dial("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(20 * time.Second))
	json.NewEncoder(conn).Encode(Request{Cmd: "opt", Commit: id, Args: args})
	r := bufio.NewReader(conn)
	line, err := r.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		t.Fatal(err)
	}
	return conn, r, resp
}

func TestOptionOutput(t *testing.T) {
	_, r, resp := optConn(t, `printf '\000\377\n'; head -c 3000000 /dev/zero; printf '%s|' "$0" "$@" "$DGETT_DATA"; echo wrong >&2; exit 7`, "get", "a b", "$(id)")
	if !resp.OK {
		t.Fatal(resp.Error)
	}
	var out, errOut bytes.Buffer
	code, err := readFrames(r, &out, &errOut)
	if err != nil || code != 7 || errOut.String() != "wrong\n" {
		t.Errorf("code %d, err %v, stderr %q", code, err, errOut.String())
	}
	want := "\x00\xff\n" + strings.Repeat("\x00", 3000000) + "get|a b|$(id)|/some/data|"
	if out.String() != want {
		t.Errorf("got %d bytes, want %d", out.Len(), len(want))
	}
}

func TestOptionGone(t *testing.T) {
	if _, _, resp := optConn(t, "true", "other"); resp.OK {
		t.Error("an unknown option ran")
	}
}

func TestOptionStopsWithClient(t *testing.T) {
	conn, r, resp := optConn(t, `echo $$; sleep 60`, "get")
	if !resp.OK {
		t.Fatal(resp.Error)
	}
	head := make([]byte, 5)
	r.Read(head)
	line, _ := r.ReadString('\n')
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	for i := 0; i < 100; i++ {
		if syscall.Kill(-pid, 0) == syscall.ESRCH {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Error("still running after the client left")
}

func TestOptionConfig(t *testing.T) {
	cfg, resp := parseConfig("run = \"x\"\n[options.launcher]\nabout = \"a\"\nargs = \"<os>\"\nrun = \"y\"\n")
	if resp != nil || cfg.Options["launcher"] != (Option{"a", "<os>", "y"}) {
		t.Errorf("got %+v, %+v", cfg.Options, resp)
	}
	for _, bad := range []string{"[options.a]\nabout = \"no run\"", "[options.\"A b\"]\nrun = \"y\"", "[options.a]\nrun = \"y\"\nother = 1"} {
		if _, resp := parseConfig("run = \"x\"\n" + bad); resp == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestOptionTargets(t *testing.T) {
	o := map[string]Option{"launcher": {About: "a", Args: "<os>"}}
	ds := []Deploy{
		{App: "dog", Branch: "main", Commit: strings.Repeat("a", 40), Options: o},
		{App: "dog", Branch: "dev", Commit: strings.Repeat("b", 40), Options: o},
		{App: "dog", Branch: "dev", Commit: strings.Repeat("c", 40), Options: o},
		{App: "plain", Branch: "main", Commit: strings.Repeat("d", 40)},
	}
	for target, n := range map[string]int{"": 3, "dog": 3, "dog:main": 1, "dog:dev": 2, "dog:dev:bbbbbbb": 1, "plain": 0, "cat": 0} {
		if got := len(optDeploys(target, ds)); got != n {
			t.Errorf("%q names %d, want %d", target, got, n)
		}
	}
	far := []Deploy{
		{App: "dog-example", Branch: "main", Commit: strings.Repeat("e", 40), Hosts: []string{"dog.example.com"}, Options: o},
		{App: "dog-example", Branch: "dev", Commit: strings.Repeat("f", 40), Hosts: []string{"dev.dog.example.com"}, Options: o},
	}
	for target, n := range map[string]int{"dog": 1, "dog.example.com": 1, "do": 0, "dog-example": 2, "dog-example:dev": 1} {
		if got := len(optDeploys(target, far)); got != n {
			t.Errorf("%q names %d by host, want %d", target, got, n)
		}
	}
	if got := optDeploys("dog", append(far, ds...)); len(got) != 3 || got[0].App != "dog" {
		t.Error("a host was taken before an app of that name")
	}
	uses, _ := optList(optDeploys("dog", ds))
	if got := strings.Join(uses, ", "); got != "dog:main launcher <os>, dog:dev:bbbbbbb launcher <os>, dog:dev:ccccccc launcher <os>" {
		t.Errorf("list: %s", got)
	}
	if uses, _ := optList(ds[:1]); uses[0] != "dog launcher <os>" {
		t.Errorf("list: %s", uses[0])
	}
}

func TestLsOptions(t *testing.T) {
	ds := []Deploy{{App: "dog", Branch: "main", Commit: strings.Repeat("a", 40), Hosts: []string{"dog.localhost"}}, {App: "plain", Branch: "main", Commit: strings.Repeat("d", 40)}}
	if h, _ := lsOptions(ds, lsHeaders, lsRows(ds, time.Now())); len(h) != len(lsHeaders) {
		t.Error("a column without any options")
	}
	ds[0].Options = map[string]Option{"launcher": {}, "backup": {}}
	h, rows := lsOptions(ds, lsHeaders, lsRows(ds, time.Now()))
	at := len(h) - 2
	if h[at] != "opt" || rows[0][at].text != "backup launcher" || rows[1][at].text != "-" || rows[0][at+1].text != "dog.localhost" || len(lsHeaders) != at+1 {
		t.Errorf("headers %v, rows %v", h, rows)
	}
}
