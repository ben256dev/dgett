package main

import (
	_ "embed"
	"io"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

//go:embed deps.toml
var embeddedTools string

const (
	toolsOverride = "/etc/dgett/deps.toml"
	toolsURL      = "https://dgett.dev/deps.toml"
)

type toolsFile struct {
	Version string                       `toml:"version"`
	Tools   map[string]map[string]string `toml:"tools"`
}

var packageManagers = []struct{ name, install string }{
	{"apt", "sudo apt install"},
	{"dnf", "sudo dnf install"},
	{"pacman", "sudo pacman -S"},
}

func parseTools(raw string) map[string]map[string]string {
	var f toolsFile
	if _, err := toml.Decode(raw, &f); err != nil {
		return nil
	}
	return f.Tools
}

// extendPath puts the install dirs of tools that live off the default PATH
// (like the go.dev tarball in /usr/local/go/bin) in front of it, so dependency
// checks and builds use them over older distro packages. Only the override
// and embedded files are trusted for this, never dgett.dev.
func extendPath() {
	sources := []map[string]map[string]string{parseTools(embeddedTools)}
	if raw, err := os.ReadFile(toolsOverride); err == nil {
		sources = append([]map[string]map[string]string{parseTools(string(raw))}, sources...)
	}
	seen := map[string]bool{}
	var dirs []string
	for _, s := range sources {
		names := make([]string, 0, len(s))
		for name := range s {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			d := s[name]["path"]
			if d == "" || seen[d] {
				continue
			}
			seen[d] = true
			if fi, err := os.Stat(d); err == nil && fi.IsDir() {
				dirs = append(dirs, d)
			}
		}
	}
	if len(dirs) == 0 {
		return
	}
	path := strings.Join(dirs, string(os.PathListSeparator))
	if cur := os.Getenv("PATH"); cur != "" {
		path += string(os.PathListSeparator) + cur
	}
	os.Setenv("PATH", path)
}

func fetchTools() string {
	client := http.Client{Timeout: time.Second}
	resp, err := client.Get(toolsURL)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return ""
	}
	return string(body)
}

// installHint says how to install each missing tool. Sources are checked in
// order (override file, dgett.dev, embedded copy); the first one that knows a
// tool wins.
func installHint(missing []string) string {
	var sources []map[string]map[string]string
	if raw, err := os.ReadFile(toolsOverride); err == nil {
		sources = append(sources, parseTools(string(raw)))
	}
	sources = append(sources, parseTools(fetchTools()), parseTools(embeddedTools))

	pm := ""
	install := ""
	for _, p := range packageManagers {
		if _, err := exec.LookPath(p.name); err == nil {
			pm, install = p.name, p.install
			break
		}
	}

	var cmds, urls []string
	for _, name := range missing {
		for _, s := range sources {
			t, ok := s[name]
			if !ok {
				continue
			}
			cmd := ""
			if pkg := t[pm]; pkg != "" {
				cmd = install + " " + pkg
			}
			if cmd != "" || t["url"] != "" {
				cmds = append(cmds, cmd)
				urls = append(urls, t["url"])
			}
			break
		}
	}

	if len(cmds) == 0 {
		return ""
	}
	return hint("deps.install", "cmds", cmds, "urls", urls)
}
