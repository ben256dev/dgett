package main

import (
	"testing"
	"time"
)

func TestIsBackground(t *testing.T) {
	for _, c := range []struct {
		fg, own int
		want    bool
	}{
		{100, 100, false},
		{100, 200, true},
		{0, 200, false},
		{100, 0, false},
	} {
		if got := isBackground(c.fg, c.own); got != c.want {
			t.Errorf("isBackground(%d, %d) = %v, want %v", c.fg, c.own, got, c.want)
		}
	}
}

func TestLsRowsProc(t *testing.T) {
	now := time.Now()
	start := now.Add(-time.Hour)
	ds := []Deploy{
		{Index: 0, Commit: fakeCommit("aaaaaaa"), App: "make", Branch: "dgett", Proc: true, Running: true, PID: 7, Started: start},
		{Index: 1, Commit: fakeCommit("bbbbbbb"), App: "make", Branch: "dgett", Proc: true, PID: 8, Started: start, Ended: start.Add(90 * time.Second)},
		{Index: 2, Commit: fakeCommit("ccccccc"), App: "go", Branch: "x", Proc: true, PID: 9, Exit: 2, Started: start, Ended: start.Add(3 * time.Second)},
		{Index: 3, Commit: fakeCommit("ddddddd"), App: "sleep", Branch: "x", Proc: true, PID: 10, Exit: -1, Signal: "killed", Started: start, Ended: start.Add(5 * time.Minute)},
		{Index: 4, Commit: fakeCommit("eeeeeee"), App: "go", Branch: "x", Proc: true, Running: true, Stderr: true, PID: 11, Started: start},
	}
	rows := lsRows(ds, now)
	for _, c := range []struct {
		r, col      int
		text, style string
	}{
		{0, 1, "make", style("ls.name.0")},
		{0, 2, "dgett", ""},
		{0, 3, "proc", style("ls.proc")},
		{0, 4, "running", style("ls.running")},
		{0, 5, "1h", ""},
		{0, 6, "7", ""},
		{0, 7, "-", style("ls.none")},
		{0, 8, "-", style("ls.none")},
		{1, 4, "exited", style("ls.exited")},
		{1, 5, "1m", style("ls.idle")},
		{2, 4, "failed 2", style("ls.failed")},
		{2, 5, "3s", style("ls.idle")},
		{3, 4, "killed", style("ls.failed")},
		{4, 4, "running", style("ls.erroring")},
		{3, 5, "5m", style("ls.idle")},
	} {
		if got := rows[c.r][c.col]; got.text != c.text || got.style != c.style {
			t.Errorf("row %d col %d = %q %q, want %q %q", c.r, c.col, got.text, got.style, c.text, c.style)
		}
	}
	if got := rmTarget(ds[0]); got != "make:dgett:aaaaaaa" {
		t.Errorf("rmTarget = %q", got)
	}
}
