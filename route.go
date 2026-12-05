package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	caddyDir  = "/etc/caddy/dgett"
	caddyfile = "/etc/caddy/Caddyfile"
)

type route struct {
	commit string
	branch string
	file   string
}

var routes = map[string]*route{}

var (
	nonLabel = regexp.MustCompile(`[^a-z0-9-]+`)
	dashes   = regexp.MustCompile(`-+`)
	hex7     = regexp.MustCompile(`^[0-9a-f]{7}$`)
)

// appName is the app name for a .dgett name, which may be a domain:
// "ben256.com" gives "ben256".
func appName(name string) string {
	if i := strings.LastIndex(name, "."); i > 0 {
		name = name[:i]
	}
	return label(name)
}

func label(s string) string {
	s = strings.ToLower(s)
	s = nonLabel.ReplaceAllString(s, "-")
	s = dashes.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 63 {
		s = strings.Trim(s[:63], "-")
	}
	return s
}

type plan struct {
	app    string
	branch string
	hosts  []string
	files  map[string]string
}

func planRoutes(req Request, cfg Config) (plan, error) {
	name := cfg.Name
	if name == "" {
		name = req.Repo
	}
	p := plan{app: appName(name), files: map[string]string{}}
	if p.app == "" {
		return p, fmt.Errorf("cannot make an app name from %q, set name in .dgett", name)
	}

	base := p.app + ".localhost"
	if req.Domain != "" {
		if !domainRegexp.MatchString(req.Domain) {
			return p, fmt.Errorf("invalid domain %q", req.Domain)
		}
		if req.Dirty || req.Branch == "" {
			return p, fmt.Errorf("remote deploys need a branch checked out with no uncommitted changes")
		}
		base = req.Domain
	}

	if req.Dirty || req.Branch == "" {
		h := req.Commit[:7] + "." + base
		p.hosts = append(p.hosts, h)
		p.files[h] = p.app + "--" + req.Commit[:7] + ".caddy"
		return p, nil
	}

	bl := label(req.Branch)
	if bl == "" {
		return p, fmt.Errorf("cannot make a URL label from branch %q", req.Branch)
	}
	if hex7.MatchString(bl) {
		return p, fmt.Errorf("branch %q gives label %q, which looks like a commit digest", req.Branch, bl)
	}
	p.branch = req.Branch
	if cfg.Master != "" && req.Branch == cfg.Master {
		p.hosts = append(p.hosts, base)
		p.files[base] = p.app + ".caddy"
	} else {
		h := bl + "." + base
		p.hosts = append(p.hosts, h)
		p.files[h] = p.app + "--" + bl + ".caddy"
	}

	mu.Lock()
	defer mu.Unlock()
	for _, h := range p.hosts[:1] {
		if r := routes[h]; r != nil && r.branch != p.branch {
			return p, fmt.Errorf("branches %q and %q both map to %s", r.branch, p.branch, h)
		}
	}
	return p, nil
}

func applyRoutes(d *Deploy, p plan) ([]string, error) {
	upstream := d.Socket
	if d.w != nil {
		upstream = proxySock
	}
	changes := map[string][]byte{}
	for _, h := range p.hosts {
		changes[filepath.Join(caddyDir, p.files[h])] = []byte(fmt.Sprintf("%s {\n\treverse_proxy unix/%s\n}\n", h, upstream))
	}
	// Drop routes this branch held that the plan no longer has, like
	// main.<app> from before master stopped getting a branch host.
	stale := map[string]string{}
	if p.branch != "" {
		mu.Lock()
		for h, r := range routes {
			if r.branch != p.branch || p.files[h] != "" {
				continue
			}
			if r.file == p.app+".caddy" || strings.HasPrefix(r.file, p.app+"--") {
				stale[h] = r.commit
				changes[filepath.Join(caddyDir, r.file)] = nil
			}
		}
		mu.Unlock()
	}
	if err := applyCaddy(changes); err != nil {
		return nil, err
	}

	var urls []string
	replaced := map[string]bool{}
	mu.Lock()
	for h, c := range stale {
		if r := routes[h]; r != nil && r.commit == c {
			delete(routes, h)
			if c != d.Commit {
				replaced[c] = true
			}
		}
	}
	for _, h := range p.hosts {
		if r := routes[h]; r != nil && r.commit != d.Commit {
			replaced[r.commit] = true
		}
		routes[h] = &route{commit: d.Commit, branch: p.branch, file: p.files[h]}
		urls = append(urls, "https://"+h)
	}
	for c := range replaced {
		for _, r := range routes {
			if r.commit == c {
				delete(replaced, c)
				break
			}
		}
	}
	mu.Unlock()

	for c := range replaced {
		stop(c)
	}
	return urls, nil
}

func unroute(commit string) error {
	changes := map[string][]byte{}
	var hosts []string
	mu.Lock()
	for h, r := range routes {
		if r.commit == commit {
			hosts = append(hosts, h)
			changes[filepath.Join(caddyDir, r.file)] = nil
		}
	}
	mu.Unlock()
	if len(changes) == 0 {
		return nil
	}
	if err := applyCaddy(changes); err != nil {
		return err
	}
	mu.Lock()
	for _, h := range hosts {
		delete(routes, h)
	}
	mu.Unlock()
	return nil
}

func hostsOf(commit string) []string {
	var hosts []string
	for h, r := range routes {
		if r.commit == commit {
			hosts = append(hosts, h)
		}
	}
	return hosts
}

// caddyImports reports whether the Caddyfile has an uncommented import of
// caddyDir, without which routes are written but never served.
func caddyImports() (bool, error) {
	data, err := os.ReadFile(caddyfile)
	if err != nil {
		return false, err
	}
	for _, l := range strings.Split(string(data), "\n") {
		f := strings.Fields(l)
		if len(f) >= 2 && f[0] == "import" && strings.HasPrefix(f[1], caddyDir+"/") {
			return true, nil
		}
	}
	return false, nil
}

// caddyConfig returns the --config caddy's systemd service starts with, or ""
// if it can't tell.
func caddyConfig() string {
	out, err := exec.Command("systemctl", "show", "caddy", "-p", "ExecStart", "--value").Output()
	if err != nil {
		return ""
	}
	f := strings.Fields(string(out))
	for i := 0; i+1 < len(f); i++ {
		if f[i] == "--config" {
			return f[i+1]
		}
	}
	return ""
}

func applyCaddy(changes map[string][]byte) error {
	for _, c := range changes {
		if c == nil {
			continue
		}
		if conf := caddyConfig(); conf != "" && conf != caddyfile {
			return fmt.Errorf("caddy runs from \033[1;31m%s\033[0m, not \033[94m%s\033[0m, so deploying would replace its sites:\n\n\033[38;5;136m# move its sites into %s, then\nsudo systemctl revert caddy && sudo systemctl restart caddy\033[0m", conf, caddyfile, caddyfile)
		}
		ok, err := caddyImports()
		if err != nil {
			return err
		}
		if !ok {
			line := "import " + caddyDir + "/*.caddy"
			return fmt.Errorf("\033[94m%s\033[0m does not import \033[1;31m%s\033[0m, so no routes would be served:\n\n\033[38;5;136m# add to %s, then reload caddy\n%s\033[0m", caddyfile, caddyDir, caddyfile, line)
		}
		break
	}
	if err := os.MkdirAll(caddyDir, 0o755); err != nil {
		return err
	}
	old := map[string][]byte{}
	restore := func() {
		for p, c := range old {
			if c == nil {
				os.Remove(p)
			} else {
				os.WriteFile(p, c, 0o644)
			}
		}
	}
	for p, c := range changes {
		prev, err := os.ReadFile(p)
		if err != nil {
			prev = nil
		}
		old[p] = prev
		if c == nil {
			os.Remove(p)
		} else if err := os.WriteFile(p, c, 0o644); err != nil {
			restore()
			return err
		}
	}
	if out, err := exec.Command("caddy", "validate", "--config", caddyfile).CombinedOutput(); err != nil {
		restore()
		return fmt.Errorf("caddy validate failed:\n%s", out)
	}
	if out, err := exec.Command("caddy", "reload", "--config", caddyfile).CombinedOutput(); err != nil {
		restore()
		return fmt.Errorf("caddy reload failed:\n%s", out)
	}
	return nil
}

func waitSocket(d *Deploy, timeout time.Duration) error {
	mu.Lock()
	done := d.done
	mu.Unlock()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fi, err := os.Stat(d.Socket); err == nil && fi.Mode()&fs.ModeSocket != 0 {
			if err := os.Chown(d.Socket, -1, int(appCred.Gid)); err != nil {
				return err
			}
			return os.Chmod(d.Socket, 0o660)
		}
		select {
		case <-done:
			return errors.New("app exited before creating its socket")
		case <-time.After(100 * time.Millisecond):
		}
	}
	return fmt.Errorf("app did not create %s within %s", d.Socket, timeout)
}

func logTail(commit string, from int64, n int) string {
	data, err := os.ReadFile(filepath.Join(logsDir, commit+".log"))
	if err != nil {
		return ""
	}
	if from > 0 && from <= int64(len(data)) {
		data = data[from:]
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
