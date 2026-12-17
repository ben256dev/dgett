package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var ansi = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func plain(s string) string { return ansi.ReplaceAllString(s, "") }

func tableLines(t *testing.T, out string) []string {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(plain(out), "\n"), "\n")
	w := utf8.RuneCountInString(lines[0])
	for i, l := range lines {
		if n := utf8.RuneCountInString(l); n != w {
			t.Errorf("line %d is %d wide, want %d:\n%s", i, n, w, plain(out))
		}
	}
	return lines
}

func TestRenderTable(t *testing.T) {
	out := renderTable("gram", []string{"a", "bb"}, [][]cell{
		{{"1", ""}, {"x", style("ls.running")}},
		{{"long", style("ls.none")}, {"", ""}},
	})
	lines := tableLines(t, out)
	want := []string{
		"┌── gram ───┐",
		"│ a    │ bb │",
		"├──────┼────┤",
		"│ 1    │ x  │",
		"│ long │    │",
		"└──────┴────┘",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	if !strings.Contains(out, style("ls.running")+"x"+reset+"  "+style("table.border")+"│"+reset) {
		t.Error("style not applied inside the padding")
	}
	if !strings.Contains(out, style("table.title")+" gram "+reset) {
		t.Error("title not table.title")
	}
	if !strings.Contains(out, style("table.header")+"bb"+reset) {
		t.Error("headers not table.header")
	}
	if !strings.HasPrefix(out, style("table.border")+"┌──"+reset) || !strings.Contains(out, style("table.border")+"├──────┼────┤"+reset) {
		t.Error("box drawing not table.border")
	}
}

func TestRenderTableLongTitle(t *testing.T) {
	lines := tableLines(t, renderTable("a-very-long-hostname", []string{"#", "x"}, nil))
	if !strings.HasPrefix(lines[0], "┌─ a-very-long-hostname ─") || !strings.HasSuffix(lines[0], "┐") {
		t.Errorf("title not fitted: %s", lines[0])
	}
	if len(lines) != 4 {
		t.Errorf("empty table should be top, header, separator, bottom: %d lines", len(lines))
	}
}

func TestRenderTableTitleHidesJunctions(t *testing.T) {
	lines := tableLines(t, renderTable("host", []string{"a", "b", "c", "d"}, nil))
	left, right, _ := strings.Cut(lines[0], " host ")
	if l, r := utf8.RuneCountInString(left)-1, utf8.RuneCountInString(right)-1; l-r > 1 || r-l > 1 || !strings.HasSuffix(right, "┐") {
		t.Errorf("title not centered: %s", lines[0])
	}
	if strings.Count(lines[1], "│") != 5 || strings.Count(lines[3], "┴") != 3 {
		t.Errorf("bad junctions:\n%s", strings.Join(lines, "\n"))
	}
}

func TestUptime(t *testing.T) {
	for d, want := range map[time.Duration]string{
		-time.Second:                    "0s",
		0:                               "0s",
		59 * time.Second:                "59s",
		time.Minute:                     "1m",
		59*time.Minute + 59*time.Second: "59m",
		time.Hour:                       "1h",
		23 * time.Hour:                  "23h",
		24 * time.Hour:                  "1d",
		400 * 24 * time.Hour:            "400d",
	} {
		if got := uptime(d); got != want {
			t.Errorf("uptime(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestEnvState(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.env")
	set := filepath.Join(dir, "set.env")
	os.WriteFile(empty, nil, 0o600)
	os.WriteFile(set, []byte("A=1\n"), 0o600)
	for path, want := range map[string]string{
		filepath.Join(dir, "nope.env"): "missing",
		empty:                          "empty",
		set:                            "ok",
	} {
		if got := envState(path); got != want {
			t.Errorf("envState(%s) = %q, want %q", filepath.Base(path), got, want)
		}
	}
}

func TestLsRows(t *testing.T) {
	now := time.Now()
	c := func(p string) string { return fakeCommit(p) }
	ds := []Deploy{
		{Index: 0, Commit: c("aaaaaaa"), Branch: "dev", EnvFile: "/e/ben.env", Watch: true, Running: true, PID: 11, Started: now.Add(-3 * time.Hour), EnvState: "ok", Hosts: []string{"dev.ben.localhost"}},
		{Index: 1, Commit: c("bbbbbbb"), Branch: "main", EnvFile: "/e/c3.env", Running: true, PID: 12, Started: now.Add(-90 * time.Second), EnvState: "empty", Hosts: []string{"bbbbbbb.c3.localhost"}},
		{Index: 2, Commit: c("ccccccc"), Branch: "main", EnvFile: "/e/c3.env", Running: true, PID: 13, Started: now, EnvState: "missing", Hosts: []string{"c3.localhost"}},
		{Index: 3, Commit: c("ddddddd"), Branch: "feat", EnvFile: "/e/c3.env", PID: 14, Started: now.Add(-48 * time.Hour)},
		{Index: -1, Commit: c("eeeeeee"), Branch: "x", App: "foo", Null: true, Started: now},
	}
	rows := lsRows(ds, now)
	get := func(r, col int) cell { return rows[r][col] }
	checks := []struct {
		r, col      int
		text, style string
	}{
		{0, 0, "0", style("ls.index")},
		{0, 1, "ben", style("ls.name.0")},
		{0, 3, "watch", style("ls.watch")},
		{0, 4, "running", style("ls.running")},
		{0, 5, "3h", ""},
		{0, 6, "11", ""},
		{0, 7, "ok", style("ls.env.ok")},
		{0, 8, "dev.ben.localhost", ""},
		{1, 1, "c3", style("ls.name.1")},
		{1, 2, "main", ""},
		{1, 3, "bbbbbbb", ""},
		{1, 5, "1m", ""},
		{1, 7, "empty", style("ls.env.empty")},
		{1, 8, "bbbbbbb.c3.localhost", ""},
		{2, 1, "c3", style("ls.name.1")},
		{2, 2, "main", style("ls.same")},
		{2, 7, "missing", style("ls.env.missing")},
		{2, 8, "c3.localhost", style("ls.host")},
		{3, 1, "c3", style("ls.name.1")},
		{3, 2, "feat", ""},
		{3, 4, "stopped", style("ls.stopped")},
		{3, 5, "2d", style("ls.idle")},
		{3, 7, "-", style("ls.none")},
		{3, 8, "-", style("ls.none")},
		{4, 0, "-", style("ls.none")},
		{4, 1, "foo", style("ls.name.2")},
		{4, 4, "null", style("ls.null")},
		{4, 5, "0s", style("ls.idle")},
		{4, 6, "-", style("ls.none")},
		{4, 7, "-", style("ls.none")},
	}
	for _, k := range checks {
		if got := get(k.r, k.col); got != (cell{k.text, k.style}) {
			t.Errorf("row %d %s = %+v, want %+v", k.r, lsHeaders[k.col], got, cell{k.text, k.style})
		}
	}
	for _, r := range rows {
		if len(r) != len(lsHeaders) {
			t.Fatalf("row has %d cells, want %d", len(r), len(lsHeaders))
		}
	}
}

func TestLinkedHostsKeepAlignment(t *testing.T) {
	c := cell{"a.localhost b.localhost", style("ls.host")}
	linkHosts(&c)
	if !strings.Contains(c.text, "\033]8;;https://a.localhost\033\\"+style("ls.link")+"a.localhost"+reset+style("ls.host")+"\033]8;;\033\\") {
		t.Fatalf("host not linked: %q", c.text)
	}
	if got := width(c.text); got != len("a.localhost b.localhost") {
		t.Errorf("width = %d, want %d", got, len("a.localhost b.localhost"))
	}
	dash := cell{"-", ""}
	if linkHosts(&dash); dash.text != "-" {
		t.Errorf("dash linked: %q", dash.text)
	}
}
