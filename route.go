package main

import (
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
// "ben256.com" and "www.ben256.com" give "ben256".
func appName(name string) string {
	name = strings.TrimPrefix(strings.ToLower(name), "www.")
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
	env    string
	branch string
	hosts  []string
	files  map[string]string
	// redirect is a host that permanently redirects to hosts[0], written in
	// the same route file: the apex of a www master.
	redirect string
}

// envName names the env file and the data and cache folders of a deployment.
// With a master, the master's are kept apart from every other branch's.
func envName(app, branch string, cfg Config) string {
	if cfg.Master == "" || branch == cfg.Master {
		return app
	}
	return app + "--dev"
}

// validEnvName reports whether name is one envName can give.
func validEnvName(name string) bool {
	app := strings.TrimSuffix(name, "--dev")
	return app != "" && label(app) == app
}

// deployID is the id of a commit deployment. A commit deployed both as master
// and as another branch runs twice, once with each env.
func (p plan) deployID(commit string) string {
	return commit + strings.TrimPrefix(p.env, p.app)
}

func planRoutes(req Request, cfg Config) (plan, error) {
	name := cfg.Name
	if name == "" {
		name = req.Repo
	}
	p := plan{app: appName(name), files: map[string]string{}}
	if p.app == "" {
		return p, msgErr("route.no_app_name", "name", name)
	}

	base, master := p.app+".localhost", ""
	if req.Domain != "" {
		if !domainRegexp.MatchString(req.Domain) {
			return p, msgErr("route.bad_domain", "domain", req.Domain)
		}
		if req.Dirty || req.Branch == "" {
			return p, msgErr("route.remote_needs_branch")
		}
		base = strings.TrimPrefix(req.Domain, "www.")
		if base != req.Domain {
			master = req.Domain
		}
	}

	if req.Dirty || req.Branch == "" {
		p.env = envName(p.app, "", cfg)
		h := req.Commit[:7] + "." + base
		p.hosts = append(p.hosts, h)
		p.files[h] = p.app + "--" + req.Commit[:7] + ".caddy"
		return p, nil
	}

	bl := label(req.Branch)
	if bl == "" {
		return p, msgErr("route.no_label", "branch", req.Branch)
	}
	if hex7.MatchString(bl) {
		return p, msgErr("route.label_is_digest", "branch", req.Branch, "label", bl)
	}
	p.branch = req.Branch
	p.env = envName(p.app, req.Branch, cfg)
	if cfg.Master != "" && req.Branch == cfg.Master {
		if master != "" {
			p.hosts = append(p.hosts, master)
			p.files[master] = p.app + ".caddy"
			p.redirect = base
		} else {
			p.hosts = append(p.hosts, base)
			p.files[base] = p.app + ".caddy"
		}
	} else {
		h := bl + "." + base
		p.hosts = append(p.hosts, h)
		p.files[h] = p.app + "--" + bl + ".caddy"
	}

	mu.Lock()
	defer mu.Unlock()
	for _, h := range p.hosts[:1] {
		if r := routes[h]; r != nil && r.branch != p.branch {
			return p, msgErr("route.collision", "a", r.branch, "b", p.branch, "host", h)
		}
	}
	return p, nil
}

func applyRoutes(d *Deploy, p plan, saved savedDeployment) ([]string, error) {
	upstream := d.Socket
	if d.w != nil {
		upstream = proxySock
	}
	changes := map[string][]byte{}
	for _, h := range p.hosts {
		changes[filepath.Join(caddyDir, p.files[h])] = []byte(fmt.Sprintf("%s {\n\treverse_proxy unix/%s\n}\n", h, upstream))
	}
	if p.redirect != "" {
		f := filepath.Join(caddyDir, p.files[p.hosts[0]])
		changes[f] = append(changes[f], fmt.Sprintf("\n%s {\n\tredir https://%s{uri} permanent\n}\n", p.redirect, p.hosts[0])...)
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

	saveDeployment(saved, p, changes)
	for c := range replaced {
		retire(c)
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
			return msgErr("caddy.wrong_config", "config", conf, "caddyfile", caddyfile)
		}
		ok, err := caddyImports()
		if err != nil {
			return err
		}
		if !ok {
			line := "import " + caddyDir + "/*.caddy"
			return msgErr("caddy.no_import", "caddyfile", caddyfile, "caddy_dir", caddyDir, "line", line)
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
		return msgErr("caddy.validate_failed", "output", string(out))
	}
	if out, err := exec.Command("caddy", "reload", "--config", caddyfile).CombinedOutput(); err != nil {
		restore()
		return msgErr("caddy.reload_failed", "output", string(out))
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
			return msgErr("deploy.exited")
		case <-time.After(100 * time.Millisecond):
		}
	}
	return msgErr("deploy.no_socket", "socket", d.Socket, "timeout", timeout)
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
