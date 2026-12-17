package main

import (
	"strings"
	"testing"
)

func TestPlanRoutesWWW(t *testing.T) {
	cfg := Config{Name: "www.ben256.com", Master: "main"}
	commit := strings.Repeat("a", 40)
	cases := []struct {
		branch, env, id, host, file, redirect string
	}{
		{"main", "ben256", commit, "www.ben256.com", "ben256.caddy", "ben256.com"},
		{"dev", "ben256--dev", commit + "--dev", "dev.ben256.com", "ben256--dev.caddy", ""},
	}
	for _, c := range cases {
		p, err := planRoutes(Request{Commit: commit, Branch: c.branch, Domain: "www.ben256.com"}, cfg)
		if err != nil {
			t.Fatalf("%s: %v", c.branch, err)
		}
		if p.app != "ben256" || p.env != c.env || p.deployID(commit) != c.id || p.hosts[0] != c.host || p.files[c.host] != c.file || p.redirect != c.redirect {
			t.Errorf("%s: got app %q env %q id %q hosts %v files %v redirect %q", c.branch, p.app, p.env, p.deployID(commit), p.hosts, p.files, p.redirect)
		}
	}
}

func TestEnvName(t *testing.T) {
	if got := envName("app", "dev", Config{}); got != "app" {
		t.Errorf("no master: got %q", got)
	}
	if got := envName("app", "", Config{Master: "main"}); got != "app--dev" {
		t.Errorf("dirty: got %q", got)
	}
	for name, want := range map[string]bool{"app": true, "app--dev": true, "my-app--dev": true, "--dev": false, "App": false, "app--x": false, "": false} {
		if validEnvName(name) != want {
			t.Errorf("validEnvName(%q) = %v", name, !want)
		}
	}
}
