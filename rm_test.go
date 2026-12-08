package main

import (
	"strings"
	"testing"
	"time"
)

func TestIsPos(t *testing.T) {
	for arg, want := range map[string]bool{
		"0": true, "7": true, "42": true, "999": true,
		"1000": false, "": false, "-1": false, "+1": false, "1a": false,
		"abc": false, "3af1a44": false, "foo:main": false, " 1": false,
	} {
		if got := isPos(arg); got != want {
			t.Errorf("isPos(%q) = %v, want %v", arg, got, want)
		}
	}
}

func TestAllPos(t *testing.T) {
	cases := []struct {
		args []string
		want bool
	}{
		{nil, false},
		{[]string{}, false},
		{[]string{"1"}, true},
		{[]string{"1", "2", "30"}, true},
		{[]string{"1", "ls"}, false},
		{[]string{"rm", "1"}, false},
		{[]string{"1000"}, false},
	}
	for _, c := range cases {
		if got := allPos(c.args); got != c.want {
			t.Errorf("allPos(%q) = %v, want %v", c.args, got, c.want)
		}
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"foo:main:abc1234": "foo:main:abc1234",
		"foo:main:*":       "'foo:main:*'",
		"foo:it's":         `'foo:it'\''s'`,
		"a b":              "'a b'",
		"feat/x":           "feat/x",
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRmTarget(t *testing.T) {
	commit := "3af1a44" + strings.Repeat("0", 33)
	cases := []struct {
		d    Deploy
		want string
	}{
		{Deploy{Commit: commit, Branch: "main", EnvFile: "/etc/dgett/env/c3.env"}, "c3:main:3af1a44"},
		{Deploy{Commit: commit, Branch: "dev", EnvFile: "/etc/dgett/env/ben256.env", Watch: true}, "ben256:dev:watch"},
		{Deploy{Commit: commit, Branch: "bar", App: "foo", Null: true}, "foo:bar:3af1a44"},
	}
	for _, c := range cases {
		if got := rmTarget(c.d); got != c.want {
			t.Errorf("rmTarget = %q, want %q", got, c.want)
		}
	}
}

func TestNullNameRegexp(t *testing.T) {
	for name, want := range map[string]bool{
		"foo": true, "foo.com": true, "feat/x": true, "a-b_c": true, "0": true,
		"": false, "a:b": false, "*": false, "a b": false, "-x": false, ".x": false, "a*": false,
	} {
		if got := nullNameRegexp.MatchString(name); got != want {
			t.Errorf("nullNameRegexp(%q) = %v, want %v", name, got, want)
		}
	}
}

// withDeploys swaps in a fake daemon state for one test.
func withDeploys(t *testing.T, ds ...*Deploy) {
	t.Helper()
	oldDeploys, oldIndex, oldPending := deploys, lsIndex, pending
	deploys = map[string]*Deploy{}
	lsIndex = nil
	pending.commit = ""
	for _, d := range ds {
		if d.done == nil {
			d.done = make(chan struct{})
		}
		deploys[d.Commit] = d
	}
	t.Cleanup(func() { deploys, lsIndex, pending = oldDeploys, oldIndex, oldPending })
}

func fakeCommit(prefix string) string {
	return prefix + strings.Repeat("0", 40-len(prefix))
}

func fakeNull(app, branch, prefix string, started time.Time) *Deploy {
	return &Deploy{Commit: fakeCommit(prefix), App: app, Branch: branch, Null: true, Started: started}
}

func TestListIndex(t *testing.T) {
	t0 := time.Now()
	a := fakeNull("foo", "main", "aaaaaaa", t0)
	b := fakeNull("foo", "main", "bbbbbbb", t0.Add(time.Second))
	c := fakeNull("foo", "feat", "ccccccc", t0.Add(2*time.Second))
	withDeploys(t, a, b, c)

	// Without an index request nothing is numbered.
	for _, d := range list(false).Deploys {
		if d.Index != -1 {
			t.Errorf("%s: index %d before any ls, want -1", d.Commit[:7], d.Index)
		}
	}

	got := list(true).Deploys
	for i, want := range []string{a.Commit, b.Commit, c.Commit} {
		if got[i].Commit != want || got[i].Index != i {
			t.Errorf("row %d = %s #%d, want %s #%d", i, got[i].Commit[:7], got[i].Index, want[:7], i)
		}
	}

	// A deploy started after the last ls has no index until the next one,
	// and the others keep theirs.
	d := fakeNull("foo", "main", "ddddddd", t0.Add(3*time.Second))
	d.done = make(chan struct{})
	deploys[d.Commit] = d
	for _, r := range list(false).Deploys {
		want := map[string]int{a.Commit: 0, b.Commit: 1, c.Commit: 2, d.Commit: -1}[r.Commit]
		if r.Index != want {
			t.Errorf("%s: index %d, want %d", r.Commit[:7], r.Index, want)
		}
	}
	if list(true).Deploys[3].Index != 3 {
		t.Error("new deploy not numbered by the next ls")
	}
}

func TestListTiebreak(t *testing.T) {
	t0 := time.Now()
	withDeploys(t,
		fakeNull("foo", "main", "ccccccc", t0),
		fakeNull("foo", "main", "aaaaaaa", t0),
		fakeNull("foo", "main", "bbbbbbb", t0),
	)
	for i := 0; i < 20; i++ {
		got := list(true).Deploys
		if got[0].Commit[0] != 'a' || got[1].Commit[0] != 'b' || got[2].Commit[0] != 'c' {
			t.Fatalf("equal start times not ordered by commit: %s %s %s", got[0].Commit[:1], got[1].Commit[:1], got[2].Commit[:1])
		}
	}
}

func TestListNullRunning(t *testing.T) {
	d := fakeNull("foo", "main", "aaaaaaa", time.Now())
	withDeploys(t, d)
	if !list(true).Deploys[0].Running {
		t.Error("open null deploy not running")
	}
	close(d.done)
	if list(true).Deploys[0].Running {
		t.Error("closed null deploy still running")
	}
}

func TestTakePending(t *testing.T) {
	withDeploys(t)
	pending.pos, pending.commit, pending.at = 2, "c2", time.Now()
	if got := takePending(2, "c2"); got != "" {
		t.Errorf("confirming the pending command reported %q", got)
	}
	if pending.commit != "" {
		t.Error("takePending left the confirmation pending")
	}

	pending.pos, pending.commit, pending.at = 2, "c2", time.Now()
	if got := takePending(3, "c3"); got != "dgett rm 2" {
		t.Errorf("other index: got %q, want %q", got, "dgett rm 2")
	}

	pending.pos, pending.commit, pending.at = 2, "c2", time.Now()
	if got := takePending(2, "other"); got != "dgett rm 2" {
		t.Errorf("same index, different deploy: got %q", got)
	}

	pending.pos, pending.commit, pending.at = 2, "c2", time.Now().Add(-2*confirmWindow)
	if got := takePending(-1, ""); got != "" {
		t.Errorf("expired confirmation reported %q", got)
	}

	if got := takePending(-1, ""); got != "" {
		t.Errorf("nothing pending reported %q", got)
	}
}

// The tests below only take paths of rmPos that remove nothing: removal
// writes /var/lib/dgett and is covered by test/run.sh against the daemon.

func TestRmPosAsks(t *testing.T) {
	withDeploys(t, fakeNull("foo", "main", "aaaaaaa", time.Now()))
	list(true)
	resp := rmPos(0)
	if resp.OK {
		t.Fatal("first rm N removed without asking")
	}
	if !strings.Contains(resp.Error, "are you sure you want to delete") || !strings.Contains(resp.Error, "foo:main:aaaaaaa") {
		t.Errorf("error = %q", resp.Error)
	}
	if !strings.Contains(resp.Hint, "run again to confirm:\ndgett rm 0") {
		t.Errorf("hint = %q", resp.Hint)
	}
	if strings.Contains(resp.Hint, "#") {
		t.Errorf("hint has a # comment: %q", resp.Hint)
	}
	if resp.Cancelled != "" {
		t.Errorf("nothing was pending but cancelled %q", resp.Cancelled)
	}
	if pending.pos != 0 || pending.commit != fakeCommit("aaaaaaa") {
		t.Error("ask did not record a pending confirmation")
	}
}

func TestRmPosOtherIndexCancels(t *testing.T) {
	t0 := time.Now()
	withDeploys(t, fakeNull("foo", "main", "aaaaaaa", t0), fakeNull("foo", "main", "bbbbbbb", t0.Add(time.Second)))
	list(true)
	rmPos(0)
	resp := rmPos(1)
	if resp.OK {
		t.Fatal("rm 1 after rm 0 removed without asking")
	}
	if resp.Cancelled != "dgett rm 0" {
		t.Errorf("cancelled = %q, want %q", resp.Cancelled, "dgett rm 0")
	}
	if pending.pos != 1 {
		t.Errorf("pending is #%d, want #1", pending.pos)
	}
}

func TestRmPosOutOfRange(t *testing.T) {
	withDeploys(t, fakeNull("foo", "main", "aaaaaaa", time.Now()))
	list(true)
	rmPos(0)
	for _, pos := range []int{1, 99, -1} {
		pending.pos, pending.commit, pending.at = 0, fakeCommit("aaaaaaa"), time.Now()
		resp := rmPos(pos)
		if resp.OK || !strings.Contains(resp.Error, "no deployment") {
			t.Errorf("rmPos(%d) = %+v", pos, resp)
		}
		if !strings.Contains(resp.Hint, "dgett ls") {
			t.Errorf("rmPos(%d) hint = %q", pos, resp.Hint)
		}
		if resp.Cancelled != "dgett rm 0" || pending.commit != "" {
			t.Errorf("rmPos(%d) did not cancel the pending rm 0", pos)
		}
	}
}

func TestRmPosRemovedSinceLs(t *testing.T) {
	d := fakeNull("foo", "main", "aaaaaaa", time.Now())
	withDeploys(t, d)
	list(true)
	delete(deploys, d.Commit)
	resp := rmPos(0)
	if resp.OK || !strings.Contains(resp.Error, "was removed since the last") {
		t.Errorf("resp = %+v", resp)
	}
}

func TestRmPosNoLs(t *testing.T) {
	withDeploys(t, fakeNull("foo", "main", "aaaaaaa", time.Now()))
	if resp := rmPos(0); resp.OK || !strings.Contains(resp.Error, "no deployment") {
		t.Errorf("rm 0 before any ls: %+v", resp)
	}
}

func TestRmPosExpired(t *testing.T) {
	withDeploys(t, fakeNull("foo", "main", "aaaaaaa", time.Now()))
	list(true)
	rmPos(0)
	pending.at = time.Now().Add(-2 * confirmWindow)
	if resp := rmPos(0); resp.OK || !strings.Contains(resp.Error, "are you sure") {
		t.Errorf("expired confirmation was accepted: %+v", resp)
	}
}

func TestLsResetsPending(t *testing.T) {
	withDeploys(t, fakeNull("foo", "main", "aaaaaaa", time.Now()))
	list(true)
	rmPos(0)
	list(true)
	if pending.commit != "" {
		t.Error("ls kept the pending confirmation")
	}
	list(false)
	rmPos(0)
	list(false)
	if pending.commit == "" {
		t.Error("an internal list without renumbering cleared the confirmation")
	}
}
