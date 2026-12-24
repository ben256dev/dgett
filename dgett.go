package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/BurntSushi/toml"
	"github.com/ben256dev/dgett/dgettenv"
	"io"
	"io/fs"
	"log"
	"net"
	"os"
	"os/exec"
	"os/user"
	pathpkg "path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time"
)

//go:embed templates/*.dgett templates/config.toml
var templates embed.FS

const sockPath = "/run/dgett/dgett.sock"
const repoPath = "/var/lib/dgett/repo.git"

var (
	mu      sync.Mutex
	deploys = map[string]*Deploy{}
	lsIndex []string
	pending struct {
		pos     []int
		commits []string
		at      time.Time
	}
)

const (
	buildsDir = "/var/lib/dgett/builds"
	runDir    = "/run/dgett"
	logsDir   = "/var/log/dgett"
	dataDir   = "/var/lib/dgett/data"
	envDir    = "/etc/dgett/env"
	appRunDir = "/run/dgett/apps"
	keysDir   = "/var/lib/dgett/keys"
)

var gitMu sync.Mutex

var opMu sync.Mutex

type Deploy struct {
	Commit  string    `json:"commit"`
	PID     int       `json:"pid"`
	Started time.Time `json:"started"`
	Socket  string    `json:"socket"`
	Running bool      `json:"running"`
	Hosts   []string  `json:"hosts,omitempty"`
	EnvFile string    `json:"env_file"`
	Watch   bool      `json:"watch,omitempty"`
	Branch  string    `json:"branch,omitempty"`
	Path    string    `json:"path,omitempty"`
	Index   int       `json:"index"`
	App     string    `json:"app,omitempty"`
	// EnvState is "ok", "empty" or "missing" for the env file.
	EnvState string `json:"env_state,omitempty"`
	Null     bool   `json:"null,omitempty"`
	// Proc is a command run with "dgett <cmd>... &"; Exit, Signal and
	// Ended are set once it finishes.
	Proc   bool      `json:"proc,omitempty"`
	Cmd    string    `json:"cmd,omitempty"`
	Exit   int       `json:"exit,omitempty"`
	Signal string    `json:"signal,omitempty"`
	Ended  time.Time `json:"ended,omitempty"`
	// Stderr is set once a Proc writes to stderr.
	Stderr bool `json:"stderr,omitempty"`
	// Options are what the app offers through "dgett opt".
	Options map[string]Option `json:"options,omitempty"`
	rt      runtime
	done    chan struct{}
	w       *watcher
	ln      net.Listener
}

func (d Deploy) localName() string {
	if d.App != "" {
		return d.App
	}
	if d.EnvFile == "" {
		return ""
	}
	return strings.TrimSuffix(filepath.Base(d.EnvFile), ".env")
}

type Request struct {
	Cmd    string `json:"cmd"`
	Commit string `json:"commit"`
	Config string `json:"config"`
	Branch string `json:"branch"`
	Dirty  bool   `json:"dirty"`
	Repo   string `json:"repo"`
	App    string `json:"app"`
	Path   string `json:"path,omitempty"`
	Domain string `json:"domain,omitempty"`
	Env    string `json:"env,omitempty"`
	Index  bool   `json:"index,omitempty"`
	Pos    []int  `json:"positions,omitempty"`
	// Args, Dir and Environ are the command a "run" request starts.
	Args    []string `json:"args,omitempty"`
	Dir     string   `json:"dir,omitempty"`
	Environ []string `json:"environ,omitempty"`
	// Notify is the global config's notify URL for a "run" request.
	Notify string `json:"notify,omitempty"`
}

type Response struct {
	OK       bool     `json:"ok"`
	Error    string   `json:"error,omitempty"`
	Hint     string   `json:"hint,omitempty"`
	Deploys  []Deploy `json:"deploys,omitempty"`
	URLs     []string `json:"urls,omitempty"`
	Template string   `json:"template,omitempty"`
	Env      string   `json:"env,omitempty"`
	EnvApp   string   `json:"env_app,omitempty"`
	// Cancelled is the "dgett rm N" whose pending confirmation this
	// request cancelled.
	Cancelled string `json:"cancelled,omitempty"`
}

type Config struct {
	Name         string            `toml:"name"`
	Master       string            `toml:"master"`
	Dependencies []string          `toml:"dependencies"`
	Build        string            `toml:"build"`
	Run          string            `toml:"run"`
	Rebuild      string            `toml:"rebuild"`
	Final        string            `toml:"final"`
	Watch        []string          `toml:"watch"`
	Remotes      map[string]string `toml:"remotes"`
	Options      map[string]Option `toml:"options"`
}

const configTemplate = `dependencies = ["go"]
build = "go build -o app ."
run = "./app"
`

var appCred *syscall.Credential
var appUser string

func loadAppUser() {
	u, err := user.Lookup("dgett")
	if err != nil {
		log.Fatal(err)
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	appCred = &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}
	appUser = u.Username
}

func export(commit, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.Chown(dir, int(appCred.Uid), int(appCred.Gid)); err != nil {
		return err
	}

	archive := exec.Command("git", "--git-dir="+repoPath, "archive", commit)
	extract := exec.Command("tar", "-x", "-C", dir)
	extract.SysProcAttr = &syscall.SysProcAttr{Credential: appCred}

	var archiveErr, extractErr bytes.Buffer
	archive.Stderr = &archiveErr
	extract.Stderr = &extractErr

	pipe, err := archive.StdoutPipe()
	if err != nil {
		return err
	}
	extract.Stdin = pipe

	if err := extract.Start(); err != nil {
		return err
	}
	if err := archive.Run(); err != nil {
		extract.Wait()
		return msgErr("deploy.git_archive", "err", err, "output", archiveErr.String())
	}
	if err := extract.Wait(); err != nil {
		return msgErr("deploy.tar", "err", err, "output", extractErr.String())
	}
	return nil
}

func deploy(req Request, cfg Config) Response {
	p, err := planRoutes(req, cfg)
	if err != nil {
		return Response{Error: err.Error()}
	}

	id := p.deployID(req.Commit)
	mu.Lock()
	d, exists := deploys[id]
	mu.Unlock()
	if !exists {
		var resp Response
		if d, resp = start(req.Commit, id, req.Branch, p, "https://"+p.hosts[0], cfg); d == nil {
			return resp
		}
	}

	urls, err := applyRoutes(d, p, savedDeployment{ID: d.Commit, Req: req})
	if err != nil {
		if !exists {
			stop(id)
		}
		return Response{Error: err.Error()}
	}
	return Response{OK: true, URLs: urls}
}

func appDirs(app string) (data, env string, err error) {
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return "", "", err
	}
	if err := os.Chown(dataDir, 0, int(appCred.Gid)); err != nil {
		return "", "", err
	}
	data = filepath.Join(dataDir, app)
	if err := os.MkdirAll(data, 0o750); err != nil {
		return "", "", err
	}
	if err := os.Chown(data, int(appCred.Uid), int(appCred.Gid)); err != nil {
		return "", "", err
	}
	cache := filepath.Join(cacheDir, app)
	if err := os.MkdirAll(cache, 0o750); err != nil {
		return "", "", err
	}
	if err := os.Chown(cache, int(appCred.Uid), int(appCred.Gid)); err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(envDir, 0o755); err != nil {
		return "", "", err
	}
	env = filepath.Join(envDir, app+".env")
	f, err := os.OpenFile(env, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err == nil {
		f.Close()
		if err := os.Chown(env, 0, int(appCred.Gid)); err != nil {
			return "", "", err
		}
	} else if !errors.Is(err, fs.ErrExist) {
		return "", "", err
	}
	return data, env, nil
}

// start builds and runs commit as deployment id, with p's env.
func start(commit, id, branch string, p plan, url string, cfg Config) (*Deploy, Response) {
	app := p.env
	data, env, err := appDirs(app)
	if err != nil {
		return nil, Response{Error: msg("deploy.app_folders", "err", err)}
	}

	dir := filepath.Join(buildsDir, id)
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		if err := export(commit, dir); err != nil {
			os.RemoveAll(dir)
			return nil, Response{Error: msg("deploy.export_failed", "err", err)}
		}
	}

	cache := filepath.Join(cacheDir, app)
	var buildTime time.Duration
	if cfg.Build != "" {
		build := exec.Command("sh", "-c", cfg.Build)
		build.Dir = dir
		build.SysProcAttr = &syscall.SysProcAttr{Credential: appCred}
		build.Env = append(os.Environ(), "HOME=/var/lib/dgett/home", "DGETT_BUILD=1", "DGETT_CACHE="+cache)
		t := time.Now()
		out, err := build.CombinedOutput()
		buildTime = time.Since(t)
		if err != nil {
			return nil, Response{Error: msg("deploy.build_failed", "output", string(out))}
		}
	}

	os.MkdirAll(logsDir, 0o755)
	if err := os.MkdirAll(appRunDir, 0o750); err != nil {
		return nil, Response{Error: msg("deploy.socket_folder", "err", err)}
	}
	if err := os.Chown(appRunDir, int(appCred.Uid), int(appCred.Gid)); err != nil {
		return nil, Response{Error: msg("deploy.socket_folder", "err", err)}
	}
	sock := filepath.Join(appRunDir, id+".sock")
	report := filepath.Join(appRunDir, id+".report")
	os.Remove(sock)
	os.Remove(report)

	logf, err := os.OpenFile(filepath.Join(logsDir, id+".log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, Response{Error: msg("deploy.log_file", "err", err)}
	}
	logStart, _ := logf.Seek(0, io.SeekEnd)
	if cfg.Build != "" {
		fmt.Fprintf(logf, "dgett: build %.1fs\n", buildTime.Seconds())
	}

	run := exec.Command("sh", "-c", cfg.Run)
	run.Dir = dir
	run.Env = append(os.Environ(), "DGETT_SOCKET="+sock, "DGETT_DATA="+data, "DGETT_CACHE="+cache, "DGETT_ENV="+env, "DGETT_REPORT="+report, "DGETT_URL="+url)
	run.Stdout, run.Stderr = logf, logf
	run.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Credential: appCred}
	if err := run.Start(); err != nil {
		logf.Close()
		return nil, Response{Error: msg("deploy.start_failed", "err", err)}
	}

	d := &Deploy{
		Commit:  id,
		App:     p.app,
		Branch:  branch,
		PID:     run.Process.Pid,
		Started: time.Now(),
		Socket:  sock,
		EnvFile: env,
		Options: cfg.Options,
		rt:      runtime{dir, run.Env, appCred},
		done:    make(chan struct{}),
	}
	go func() {
		run.Wait()
		logf.Close()
		close(d.done)
	}()

	mu.Lock()
	deploys[id] = d
	mu.Unlock()

	if err := waitSocket(d, 5*time.Second); err != nil {
		tail := logTail(id, logStart, 20)
		stop(id)
		if r, ok := readReport(report, app); ok && len(r.MissingEnv) > 0 {
			return nil, missingEnvError(r, app)
		}
		return nil, Response{Error: msg("deploy.start_failed_log", "err", err, "log", tail)}
	}
	readReport(report, app)
	return d, Response{OK: true}
}

func readReport(path, app string) (dgettenv.Report, bool) {
	var r dgettenv.Report
	data, err := os.ReadFile(path)
	os.Remove(path)
	if err != nil || json.Unmarshal(data, &r) != nil {
		return r, false
	}
	if len(r.Keys) > 0 {
		if keys, err := json.Marshal(r.Keys); err == nil && os.MkdirAll(keysDir, 0o755) == nil {
			os.WriteFile(filepath.Join(keysDir, app+".json"), keys, 0o644)
		}
	}
	return r, true
}

func envTemplate(app string) Response {
	if !validEnvName(app) {
		return Response{Error: msg("env.bad_app", "app", app)}
	}
	data, err := os.ReadFile(filepath.Join(keysDir, app+".json"))
	if err != nil {
		return Response{Error: msg("env.no_template", "app", app)}
	}
	var keys []dgettenv.Key
	if err := json.Unmarshal(data, &keys); err != nil {
		return Response{Error: msg("env.template_error", "app", app, "err", err)}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n", filepath.Join(envDir, app+".env"))
	for _, k := range keys {
		if k.Required {
			b.WriteString(k.Name + "=\n")
		}
	}
	b.WriteString("\n")
	for _, k := range keys {
		if !k.Required {
			fmt.Fprintf(&b, "%s=%s\n", k.Name, k.Default)
		}
	}
	return Response{OK: true, Template: b.String()}
}

func envGet(app string) Response {
	if !validEnvName(app) {
		return Response{Error: msg("env.bad_app", "app", app)}
	}
	data, err := os.ReadFile(filepath.Join(envDir, app+".env"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Response{Error: err.Error()}
	}
	return Response{OK: true, Env: string(data)}
}

func envSet(app, env string) Response {
	if !validEnvName(app) {
		return Response{Error: msg("env.bad_app", "app", app)}
	}
	_, path, err := appDirs(app)
	if err != nil {
		return Response{Error: msg("deploy.app_folders", "err", err)}
	}
	f, err := os.CreateTemp(envDir, "."+app+".env.*")
	if err != nil {
		return Response{Error: err.Error()}
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_, err = f.WriteString(env)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chown(tmp, 0, int(appCred.Gid))
	}
	if err == nil {
		err = os.Chmod(tmp, 0o640)
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		return Response{Error: msg("env.write_failed", "path", path, "err", err)}
	}
	return Response{OK: true}
}

func missingEnvError(r dgettenv.Report, app string) Response {
	const shown = 3
	keys := r.MissingEnv
	if len(keys) > shown {
		keys = append(keys[:shown:shown], "...")
	}
	h := ""
	if len(r.Keys) > 0 {
		h = hint("env.template_hint", "app", app)
	}
	if fi, err := os.Stat(r.EnvFile); err == nil && fi.Size() == 0 && strings.HasPrefix(r.EnvFile, envDir+"/") {
		return Response{
			Error:  msg("env.created_empty", "file", r.EnvFile),
			Hint:   h,
			EnvApp: app,
		}
	}
	key := "env.missing"
	if len(r.MissingEnv) == 1 {
		key = "env.missing_one"
	}
	return Response{
		Error:  msg(key, "n", len(r.MissingEnv), "keys", strings.Join(keys, ", "), "file", r.EnvFile),
		Hint:   h,
		EnvApp: app,
	}
}

func remove(commit string) Response {
	mu.Lock()
	_, ok := deploys[commit]
	mu.Unlock()
	if !ok {
		return Response{Error: msg("deploy.not_deployed", "commit", commit)}
	}
	if err := unroute(commit); err != nil {
		return Response{Error: err.Error()}
	}
	forgetDeployment(commit)
	retire(commit)
	return Response{OK: true}
}

func stop(commit string) {
	mu.Lock()
	d, ok := deploys[commit]
	delete(deploys, commit)
	var pid int
	var done chan struct{}
	var draining []*gen
	if ok {
		pid, done = d.PID, d.done
		if d.w != nil {
			close(d.w.quit)
			draining = append(draining, d.w.draining...)
		}
	}
	mu.Unlock()
	if !ok {
		return
	}
	if d.Null {
		d.ln.Close()
		close(d.done)
		return
	}

	for _, g := range draining {
		syscall.Kill(-g.pid, syscall.SIGKILL)
	}
	killGroup(pid, done)
	os.Remove(d.Socket)
	if d.w != nil {
		return
	}

	gitMu.Lock()
	os.RemoveAll(filepath.Join(buildsDir, commit))
	gitMu.Unlock()
}

// retire stops deployment id and, once no deployment of its commit is left,
// lets the commit go.
func retire(id string) {
	stop(id)
	commit := id[:min(40, len(id))]
	if !hashRegexp.MatchString(commit) {
		return
	}
	mu.Lock()
	for other := range deploys {
		if strings.HasPrefix(other, commit) {
			mu.Unlock()
			return
		}
	}
	mu.Unlock()
	gitMu.Lock()
	defer gitMu.Unlock()
	exec.Command("git", "--git-dir="+repoPath, "update-ref", "-d", "refs/dgett/"+commit).Run()
}

func killGroup(pid int, done chan struct{}) {
	syscall.Kill(-pid, syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		syscall.Kill(-pid, syscall.SIGKILL)
		<-done
	}
}

func list(index bool) Response {
	mu.Lock()
	defer mu.Unlock()
	out := make([]Deploy, 0, len(deploys))
	for _, d := range deploys {
		c := *d
		select {
		case <-d.done:
			c.Running = false
		default:
			c.Running = true
		}
		c.Hosts = hostsOf(d.Commit)
		if !d.Null && d.EnvFile != "" {
			c.EnvState = envState(d.EnvFile)
		}
		sort.Strings(c.Hosts)
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Started.Equal(out[j].Started) {
			return out[i].Started.Before(out[j].Started)
		}
		return out[i].Commit < out[j].Commit
	})
	if index {
		pending.commits = nil
		lsIndex = make([]string, len(out))
		for i := range out {
			lsIndex[i] = out[i].Commit
		}
	}
	for i := range out {
		out[i].Index = slices.Index(lsIndex, out[i].Commit)
	}
	return Response{OK: true, Deploys: out}
}

func handle(conn net.Conn) {
	defer conn.Close()
	enc := json.NewEncoder(conn)

	var req Request
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		enc.Encode(Response{Error: msg("daemon.bad_request", "err", err)})
		return
	}
	var cancelled string
	if req.Cmd != "rmpos" {
		mu.Lock()
		cancelled = takePending(nil, nil)
		mu.Unlock()
	}

	switch req.Cmd {
	case "reset":
		enc.Encode(Response{OK: true, Cancelled: cancelled})

	case "deploy":
		if resp := checkCommit(req.Commit); resp != nil {
			enc.Encode(resp)
			return
		}
		cfg, resp := parseConfig(req.Config)
		if resp != nil {
			enc.Encode(resp)
			return
		}
		if missing := missingDeps(cfg.Dependencies); len(missing) > 0 {
			host, _ := os.Hostname()
			key := "deps.missing"
			if len(missing) == 1 {
				key = "deps.missing_one"
			}
			enc.Encode(Response{Error: msg(key, "n", len(missing), "deps", strings.Join(missing, ", "), "user", appUser+"@"+host), Hint: installHint(missing)})
			return
		}
		opMu.Lock()
		out := deploy(req, cfg)
		opMu.Unlock()
		enc.Encode(out)

	case "watch":
		cfg, resp := parseConfig(req.Config)
		if resp != nil {
			enc.Encode(resp)
			return
		}
		if missing := missingDeps(cfg.Dependencies); len(missing) > 0 {
			enc.Encode(Response{Error: msg("deps.missing_watch", "n", len(missing), "deps", strings.Join(missing, ", ")), Hint: installHint(missing)})
			return
		}
		uid, err := peerUID(conn)
		if err != nil {
			enc.Encode(Response{Error: msg("daemon.peer_credentials", "err", err)})
			return
		}
		opMu.Lock()
		out := watchDeploy(req, cfg, uid)
		opMu.Unlock()
		enc.Encode(out)

	case "rm":
		enc.Encode(rmChecked(req.Commit))

	case "rmpos":
		enc.Encode(rmPos(req.Pos))

	case "null":
		enc.Encode(nullDeploy(req.App, req.Branch))

	case "env":
		enc.Encode(envTemplate(req.App))

	case "envget":
		enc.Encode(envGet(req.App))

	case "envset":
		opMu.Lock()
		resp := envSet(req.App, req.Env)
		opMu.Unlock()
		enc.Encode(resp)

	case "ls":
		enc.Encode(list(req.Index))

	case "opt":
		runOption(conn, req.Commit, req.Args)

	case "run":
		uid, err := peerUID(conn)
		if err != nil {
			enc.Encode(Response{Error: msg("daemon.peer_credentials", "err", err)})
			return
		}
		enc.Encode(procStart(req, uid))

	default:
		enc.Encode(Response{Error: msg("daemon.unknown_command", "cmd", req.Cmd)})
	}
}

func git(env []string, args ...string) (string, error) {
	return gitIn("", env, args...)
}

func gitIn(dir string, env []string, args ...string) (string, error) {
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

func snapshot() (string, bool, error) {
	top, err := git(nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", false, err
	}
	commit, clean, _, err := snapshotDir(top)
	return commit, clean, err
}

// snapshotDir returns a commit holding the working tree of the repository at
// dir, with every checked-out submodule replaced by its files.
func snapshotDir(dir string) (commit string, clean bool, expanded bool, err error) {
	g := func(env []string, args ...string) (string, error) { return gitIn(dir, env, args...) }

	gitDir, err := g(nil, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", false, false, err
	}
	idxPath := filepath.Join(gitDir, "dgett-index")
	defer os.Remove(idxPath)
	idx := []string{"GIT_INDEX_FILE=" + idxPath}

	if _, err := g(idx, "read-tree", "HEAD"); err != nil {
		return "", false, false, err
	}
	if _, err := g(idx, "add", "-A", "--no-warn-embedded-repo"); err != nil {
		return "", false, false, err
	}
	tree, err := g(idx, "write-tree")
	if err != nil {
		return "", false, false, err
	}
	headTree, err := g(nil, "rev-parse", "HEAD^{tree}")
	if err != nil {
		return "", false, false, err
	}
	clean = tree == headTree

	entries, err := g(idx, "ls-files", "-s", "-z")
	if err != nil {
		return "", false, false, err
	}
	for _, e := range strings.Split(entries, "\x00") {
		meta, path, ok := strings.Cut(e, "\t")
		if !ok || !strings.HasPrefix(meta, "160000 ") {
			continue
		}
		link := strings.Fields(meta)[1]
		sub := filepath.Join(dir, path)
		if _, err := os.Stat(filepath.Join(sub, ".git")); err != nil {
			say("snapshot.submodule", "path", path)
			continue
		}
		subCommit, subClean, _, err := snapshotDir(sub)
		if err != nil {
			return "", false, false, err
		}
		recorded, _ := g(nil, "ls-tree", "HEAD", "--", path)
		if f := strings.Fields(recorded); !subClean || len(f) < 3 || f[2] != link {
			clean = false
		}
		if err := fetchCommit(dir, sub, subCommit); err != nil {
			return "", false, false, err
		}
		if _, err := g(idx, "update-index", "--force-remove", "--", path); err != nil {
			return "", false, false, err
		}
		if _, err := g(idx, "read-tree", "--prefix="+path+"/", subCommit+"^{tree}"); err != nil {
			return "", false, false, err
		}
		expanded = true
	}

	msg := "dgett snapshot"
	if expanded {
		if tree, err = g(idx, "write-tree"); err != nil {
			return "", false, false, err
		}
		msg = "dgett snapshot (submodules expanded)"
	} else if clean {
		head, err := g(nil, "rev-parse", "HEAD")
		return head, true, false, err
	}
	date, err := g(nil, "show", "-s", "--format=%cI", "HEAD")
	if err != nil {
		return "", false, false, err
	}
	env := []string{
		"GIT_AUTHOR_NAME=dgett", "GIT_AUTHOR_EMAIL=dgett@localhost", "GIT_AUTHOR_DATE=" + date,
		"GIT_COMMITTER_NAME=dgett", "GIT_COMMITTER_EMAIL=dgett@localhost", "GIT_COMMITTER_DATE=" + date,
	}
	commit, err = g(env, "commit-tree", tree, "-p", "HEAD", "-m", msg)
	return commit, clean, expanded, err
}

// fetchCommit copies commit and its objects from the repository at src into
// the one at dst, through a temporary ref so any commit can be fetched.
func fetchCommit(dst, src, commit string) error {
	ref := "refs/dgett/tmp/" + commit
	if _, err := gitIn(src, nil, "update-ref", ref, commit); err != nil {
		return err
	}
	defer gitIn(src, nil, "update-ref", "-d", ref)
	_, err := gitIn(dst, nil, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", src, ref)
	return err
}

func push(commit string) error {
	_, err := git(nil, "push", "--quiet", repoPath, commit+":refs/dgett/"+commit)
	return err
}

func checkout(commit string) error {
	_, err := git(nil, "checkout", "--quiet", commit, "--", repoPath)
	return err
}

func create_socket() net.Listener {
	if err := os.Remove(sockPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Fatal(err)
	}
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		log.Fatal("failed to Listen", sockPath)
	}
	g, err := user.LookupGroup("dgett-users")
	if err != nil {
		log.Fatal("lookup group \"dgett-users\" failed", err)
	}
	gid, _ := strconv.Atoi(g.Gid)
	if err := os.Chown(sockPath, -1, gid); err != nil {
		log.Fatal(err)
	}
	if err := os.Chmod(sockPath, 0o660); err != nil {
		log.Fatal(err)
	}
	return ln
}

func watch_request(conn net.Conn) bool {
	top, err := git(nil, "rev-parse", "--show-toplevel")
	if err != nil {
		log.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(top, ".dgett"))
	if err != nil {
		return false
	}
	cfg, resp := parseConfig(string(data))
	if resp != nil {
		return false
	}
	branch, _ := git(nil, "symbolic-ref", "--short", "-q", "HEAD")
	if !watched(cfg.Watch, branch) {
		return false
	}
	json.NewEncoder(conn).Encode(Request{
		Cmd:    "watch",
		Config: string(data),
		Branch: branch,
		Repo:   filepath.Base(top),
		Path:   top,
	})
	return true
}

func push_snapshot(conn net.Conn) string {
	dgst, clean, err := snapshot()
	if err != nil {
		log.Fatal(err)
	}
	branch, _ := git(nil, "symbolic-ref", "--short", "-q", "HEAD")

	push(dgst)

	top, err := git(nil, "rev-parse", "--show-toplevel")

	data, err := os.ReadFile(filepath.Join(top, ".dgett"))
	if err != nil {
		log.Fatal("no .dgett file")
	}

	json.NewEncoder(conn).Encode(Request{
		Cmd:    "deploy",
		Commit: dgst,
		Config: string(data),
		Branch: branch,
		Dirty:  !clean,
		Repo:   filepath.Base(top),
	})

	return dgst
}

var hashRegexp = regexp.MustCompile(`^[0-9a-f]{40}$`)

func rmChecked(commit string) Response {
	mu.Lock()
	d := deploys[commit]
	mu.Unlock()
	if d == nil {
		if resp := checkCommit(commit); resp != nil {
			return *resp
		}
	}
	opMu.Lock()
	defer opMu.Unlock()
	return remove(commit)
}

const confirmWindow = time.Minute

// takePending clears the pending confirmation and returns the command it
// was for, unless it was for pos and commits (or had expired). mu is held.
func takePending(pos []int, commits []string) string {
	p := pending
	pending.commits = nil
	if p.commits == nil || time.Since(p.at) >= confirmWindow || (slices.Equal(p.pos, pos) && slices.Equal(p.commits, commits)) {
		return ""
	}
	return "dgett rm " + joinInts(p.pos)
}

func joinInts(ns []int) string {
	s := make([]string, len(ns))
	for i, n := range ns {
		s[i] = strconv.Itoa(n)
	}
	return strings.Join(s, " ")
}

// rmPos removes the deployments at ls indexes pos, but only when the same
// "dgett rm N..." was asked for just before; otherwise it asks.
func rmPos(pos []int) Response {
	mu.Lock()
	var commits []string
	var targets []Deploy
	for _, n := range pos {
		if n < 0 || n >= len(lsIndex) {
			cancelled := takePending(nil, nil)
			mu.Unlock()
			e, h := errHint("rm.no_index", "n", n)
			return Response{Error: e, Hint: h, Cancelled: cancelled}
		}
		d := deploys[lsIndex[n]]
		if d == nil {
			cancelled := takePending(nil, nil)
			mu.Unlock()
			e, h := errHint("rm.index_gone", "n", n)
			return Response{Error: e, Hint: h, Cancelled: cancelled}
		}
		if !slices.Contains(commits, d.Commit) {
			commits = append(commits, d.Commit)
			targets = append(targets, *d)
		}
	}
	confirmed := slices.Equal(pending.pos, pos) && slices.Equal(pending.commits, commits) && time.Since(pending.at) < confirmWindow
	cancelled := takePending(pos, commits)
	if !confirmed {
		pending.pos, pending.commits, pending.at = pos, commits, time.Now()
	}
	mu.Unlock()
	if !confirmed {
		names := make([]string, len(targets))
		for i, d := range targets {
			names[i] = rmTarget(d)
		}
		e, h := errHint("rm.confirm_index", "target", strings.Join(names, ", "), "n", joinInts(pos))
		return Response{Error: e, Hint: h, Cancelled: cancelled}
	}
	var removed []Deploy
	for i, d := range targets {
		if resp := rmChecked(commits[i]); !resp.OK {
			resp.Deploys = removed
			return resp
		}
		removed = append(removed, d)
	}
	return Response{OK: true, Deploys: removed}
}

func checkCommit(commit string) *Response {
	if !hashRegexp.MatchString(commit) {
		return &Response{Error: msg("deploy.bad_commit", "commit", commit)}
	}
	check := exec.Command("git", "--git-dir="+repoPath, "cat-file", "-e", commit+"^{commit}")
	if check.Run() != nil {
		return &Response{Error: msg("deploy.commit_missing", "commit", commit[:7])}
	}
	return nil
}

func missingDeps(deps []string) []string {
	var missing []string
	for _, d := range deps {
		if _, err := exec.LookPath(d); err != nil {
			missing = append(missing, d)
		}
	}
	return missing
}

func parseConfig(raw string) (Config, *Response) {
	var cfg Config
	if strings.TrimSpace(raw) == "" {
		return cfg, &Response{Error: msg("config.missing"), Hint: hint("config.example", "template", configTemplate)}
	}
	md, err := toml.Decode(raw, &cfg)
	var perr toml.ParseError
	if errors.As(err, &perr) {
		return cfg, &Response{Error: msg("config.parse_error", "file", ".dgett", "err", perr.ErrorWithPosition())}
	}
	if err != nil {
		return cfg, &Response{Error: msg("config.parse_error", "file", ".dgett", "err", err)}
	}
	if extra := md.Undecoded(); len(extra) > 0 {
		return cfg, &Response{Error: msg("config.unknown_key", "file", ".dgett", "key", extra[0].String()), Hint: hint("config.example", "template", configTemplate)}
	}
	if cfg.Run == "" {
		return cfg, &Response{Error: msg("config.run_required"), Hint: hint("config.example", "template", configTemplate)}
	}
	if resp := validateRemotes(".dgett", cfg.Remotes); resp != nil {
		return cfg, resp
	}
	if resp := validateOptions(cfg.Options); resp != nil {
		return cfg, resp
	}
	for _, p := range cfg.Watch {
		if _, err := pathpkg.Match(p, ""); err != nil {
			return cfg, &Response{Error: msg("config.bad_watch", "pattern", p)}
		}
	}
	return cfg, nil
}

// resetConfirm cancels a pending "dgett rm N" confirmation, so that only
// running the same command twice in a row confirms it.
func resetConfirm() {
	conn, err := net.DialTimeout("unix", sockPath, time.Second)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(time.Second))
	json.NewEncoder(conn).Encode(Request{Cmd: "reset"})
	var resp Response
	json.NewDecoder(conn).Decode(&resp)
	cancelledConfirm = resp.Cancelled
}

// cancelledConfirm is printed when the client exits, after all other output.
var cancelledConfirm string

func printCancelled() {
	if cancelledConfirm != "" {
		say("rm.cancelled", "cmd", cancelledConfirm)
		cancelledConfirm = ""
	}
}

func exit(code int) {
	printCancelled()
	os.Exit(code)
}

func parsecommand() string {
	if len(os.Args) < 2 {
		return ""
	}
	return os.Args[1]
}

func request(req Request) Response {
	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		fatal("daemon.not_running", "err", err)
	}
	defer conn.Close()
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		fatal("daemon.send", "err", err)
	}
	var resp Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		fatal("daemon.no_reply", "err", err)
	}
	if resp.Cancelled != "" {
		cancelledConfirm = resp.Cancelled
	}
	if !resp.OK {
		fmt.Fprintln(os.Stderr, resp.Error)
		if resp.Hint != "" {
			fmt.Fprint(os.Stderr, resp.Hint)
		}
		exit(1)
	}
	return resp
}

func main() {
	log.SetFlags(0)
	defer printCancelled()
	cmd := parsecommand()
	// Plumbing resets it itself, since ux-variable and ux-message must not.
	if cmd != "" && cmd != "--daemon" && cmd != "--stdio" && !(cmd == "rm" && len(os.Args) == 3 && isPos(os.Args[2])) {
		resetConfirm()
	}
	switch cmd {
	case "--daemon":
		extendPath()
		loadAppUser()

		ln := create_socket()
		serveProxy()
		loadDeployments()
		go restoreDeployments()
		for {
			conn, err := ln.Accept()
			if err != nil {
				log.Fatalf("failed to accept on %s: %v", sockPath, err)
			}
			go handle(conn)
		}

	case "":
		if plumbing() {
			return
		}
		resetConfirm()
		requireConfig(requireRepo())
		conn, err := net.Dial("unix", sockPath)
		if err != nil {
			fatal("daemon.not_running", "err", err)
		}
		defer conn.Close()

		if !watch_request(conn) {
			push_snapshot(conn)
		}
		printDeploy(conn, "")

	case "--stdio":
		stdio()

	case "ls":
		lsCmd()

	case "rm":
		rmCmd(os.Args[2:])

	case "opt":
		optCmd(os.Args[2:])

	case "log":
		logCmd(os.Args[2:])

	case "basic.dgett", "full.dgett", "config.toml":
		data, err := templates.ReadFile("templates/" + cmd)
		if err != nil {
			log.Fatal(err)
		}
		os.Stdout.Write(data)

	case "--help", "-h":
		sayOut("usage", "caddy_dir", caddyDir, "caddyfile", caddyfile, "global", tilde(globalConfigPath()))

	default:
		rs := loadRemotes()
		if remote(rs, cmd, os.Args[2:]) {
			return
		}
		if app, ok := strings.CutSuffix(cmd, ".env"); ok {
			if len(os.Args) > 2 && os.Args[2] == "--set" {
				env, err := io.ReadAll(os.Stdin)
				if err != nil {
					log.Fatal(err)
				}
				request(Request{Cmd: "envset", App: app, Env: string(env)})
				return
			}
			fmt.Print(request(Request{Cmd: "env", App: app}).Template)
			return
		}
		if backgrounded() {
			runCmd(os.Args[1:])
			return
		}
		if len(os.Args) > 2 && isCommand(os.Args[2]) {
			rs.unknownRemoteArgs(cmd, os.Args[2:])
			exit(2)
		}
		say("unknown_command", "cmd", cmd)
		if _, err := exec.LookPath(cmd); err == nil {
			say("unknown_command.bg", "cmd", cmd, "pipe", pipeHint(), "args", strings.Join(quoteAll(os.Args[1:]), " "))
			exit(2)
		}
		if allPos(os.Args[1:]) {
			say("unknown_command.rm", "args", strings.Join(os.Args[1:], " "))
			exit(2)
		}
		rs.unknownRemote(cmd)
		exit(2)
	}
}

func editDistance(a, b string) int {
	ar, br := []rune(a), []rune(b)
	prev := make([]int, len(br)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ar); i++ {
		cur := make([]int, len(br)+1)
		cur[0] = i
		for j := 1; j <= len(br); j++ {
			cost := 1
			if ar[i-1] == br[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(br)]
}
