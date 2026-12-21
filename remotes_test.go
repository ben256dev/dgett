package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestGlobalConfigPath(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/x/cfg")
	if got := globalConfigPath(); got != "/x/cfg/dgett/config.toml" {
		t.Errorf("with XDG_CONFIG_HOME: %q", got)
	}
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", "/home/u")
	if got := globalConfigPath(); got != "/home/u/.config/dgett/config.toml" {
		t.Errorf("without XDG_CONFIG_HOME: %q", got)
	}
}

func TestTilde(t *testing.T) {
	t.Setenv("HOME", "/home/u")
	for in, want := range map[string]string{
		"/home/u/.config/dgett/config.toml": "~/.config/dgett/config.toml",
		"/home/u/app/.dgett":                "~/app/.dgett",
		"/home/user2/.dgett":                "/home/user2/.dgett",
		"/etc/x":                            "/etc/x",
		"":                                  "",
	} {
		if got := tilde(in); got != want {
			t.Errorf("tilde(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseGlobalConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	cfg, resp := parseGlobalConfig(`remotes = { 256 = "ben@host", pi = "ben@pi" }`, path)
	if resp != nil || cfg.Remotes["256"] != "ben@host" || cfg.Remotes["pi"] != "ben@pi" {
		t.Errorf("valid config: %+v %+v", cfg, resp)
	}
	if _, resp := parseGlobalConfig("", path); resp != nil {
		t.Errorf("empty config is fine, got %q", resp.Error)
	}
	for raw, want := range map[string]string{
		"remotes = [":                    "unexpected EOF",
		"bogus = 1":                      `unknown key "bogus"`,
		`run = "x"`:                      `unknown key "run"`,
		`remotes = { ls = "a@b" }`:       `bad remote name "ls"`,
		`remotes = { rm = "a@b" }`:       `bad remote name "rm"`,
		`remotes = { "A B" = "a@b" }`:    "bad remote name",
		`remotes = { x = "" }`:           `bad remote "x"`,
		`remotes = { x = "-oProxy=sh" }`: `bad remote "x"`,
	} {
		_, resp := parseGlobalConfig(raw, path)
		if resp == nil || !strings.Contains(resp.Error, want) || !strings.Contains(resp.Error, path) {
			t.Errorf("%q: got %+v, want an error with %q naming the file", raw, resp, want)
		}
	}
}

func TestParseConfigRemotes(t *testing.T) {
	if _, resp := parseConfig("run = \"x\"\nremotes = { ls = \"a@b\" }"); resp == nil || !strings.HasPrefix(resp.Error, ".dgett: bad remote name") {
		t.Errorf(".dgett remote validation: %+v", resp)
	}
}

func TestMergeRemotes(t *testing.T) {
	defs, conflicts := mergeRemotes(
		map[string]string{"256": "ben@a", "pi": "ben@pi", "both": "same@x"}, "G",
		map[string]string{"256": "ben@b", "x": "a@b", "both": "same@x"}, "L",
	)
	want := map[string]remoteDef{
		"pi":   {"pi", "ben@pi", "G"},
		"both": {"both", "same@x", "G"},
		"x":    {"x", "a@b", "L"},
	}
	if len(defs) != len(want) {
		t.Errorf("defs = %v", defs)
	}
	for name, d := range want {
		if defs[name] != d {
			t.Errorf("%s = %+v, want %+v", name, defs[name], d)
		}
	}
	c, ok := conflicts["256"]
	if !ok || len(conflicts) != 1 {
		t.Fatalf("conflicts = %v", conflicts)
	}
	if c[0] != (remoteDef{"256", "ben@a", "G"}) || c[1] != (remoteDef{"256", "ben@b", "L"}) {
		t.Errorf("conflict = %+v", c)
	}
	if _, ok := defs["256"]; ok {
		t.Error("a conflicting remote is still usable")
	}

	defs, conflicts = mergeRemotes(nil, "G", nil, "")
	if len(defs) != 0 || len(conflicts) != 0 {
		t.Error("no config gives remotes")
	}
	defs, _ = mergeRemotes(map[string]string{"a": "x@y"}, "G", nil, "")
	if defs["a"].file != "G" {
		t.Error("global remote outside a repo")
	}
}

func TestTableWith(t *testing.T) {
	if got := tableWith(map[string]string{"b": "2", "a": "1"}, `c = "user@host"`); got != `remotes = { a = "1", b = "2", c = "user@host" }` {
		t.Errorf("got %s", got)
	}
	if got := tableWith(nil, `c = "user@host"`); got != `remotes = { c = "user@host" }` {
		t.Errorf("got %s", got)
	}
}

func TestViaRemote(t *testing.T) {
	for in, want := range map[string]string{
		"dgett rm 4":                  "dgett 256 rm 4",
		"echo ntfy | dgett ls":        "echo ntfy | dgett 256 ls",
		"/etc/dgett/env/app.env":      "/etc/dgett/env/app.env",
		"are you sure you want to go": "are you sure you want to go",
	} {
		if got := viaRemote(in, "256"); got != want {
			t.Errorf("viaRemote(%q) = %q, want %q", in, got, want)
		}
	}
}
