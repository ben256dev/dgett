package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/joho/godotenv"
)

const (
	watchRunDir  = "/run/dgett/watch"
	watchDataDir = "/var/lib/dgett/watch"
	cacheDir     = "/var/lib/dgett/cache"
)

// gen is one running generation of a watched app.
type gen struct {
	pid  int
	done chan struct{}
	sock string
}

type watcher struct {
	path     string
	branch   string
	config   string
	cfg      Config
	app      string
	url      string
	uid      int
	cred     *syscall.Credential
	home     string
	name     string
	data     string
	cache    string
	report   string
	last     string
	hashes   map[string]fileHash
	hashMu   sync.Mutex
	quit     chan struct{}
	gens     int
	draining []*gen
	hub      hub
	// lastRebuild is how long the last successful rebuild took, from change
	// detected to swap; sent with "building" as the page's estimate.
	lastRebuild time.Duration
}

func watched(patterns []string, branch string) bool {
	if branch == "" {
		return false
	}
	for _, p := range patterns {
		if ok, _ := path.Match(p, branch); ok {
			return true
		}
	}
	return false
}

func peerUID(conn net.Conn) (int, error) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return 0, fmt.Errorf("not a unix socket")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *syscall.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if cerr != nil {
		return 0, cerr
	}
	return int(cred.Uid), nil
}

func (w *watcher) closed() bool {
	select {
	case <-w.quit:
		return true
	default:
		return false
	}
}

func (w *watcher) env() []string {
	return append(os.Environ(), "HOME="+w.home, "USER="+w.name, "LOGNAME="+w.name)
}

func (w *watcher) git(args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", w.path}, args...)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: w.cred}
	cmd.Env = w.env()
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

type fileHash struct {
	size  int64
	mtime int64
	sum   string
}

// sig fingerprints the content of every tracked or unignored file plus .env,
// so any edit, add or delete changes it, but a rewrite with the same content
// (a build regenerating a tracked file) does not. A file is only read again
// when its size or mtime moves.
func (w *watcher) sig() string {
	out, err := w.git("ls-files", "-co", "--exclude-standard", "-z")
	if err != nil {
		return ""
	}
	files := strings.Split(out, "\x00")
	sort.Strings(files)
	w.hashMu.Lock()
	defer w.hashMu.Unlock()
	seen := make(map[string]fileHash, len(files))
	h := sha256.New()
	for _, f := range files {
		if f == "" {
			continue
		}
		fmt.Fprint(h, f)
		if sum, ok := w.fileSum(f, seen); ok {
			fmt.Fprintf(h, " %s\n", sum)
		} else {
			fmt.Fprint(h, " -\n")
		}
	}
	w.hashes = seen
	if fi, err := os.Stat(filepath.Join(envDir, w.app+".env")); err == nil {
		fmt.Fprintf(h, "env %d %d\n", fi.Size(), fi.ModTime().UnixNano())
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (w *watcher) fileSum(f string, seen map[string]fileHash) (string, bool) {
	p := filepath.Join(w.path, f)
	fi, err := os.Lstat(p)
	if err != nil {
		return "", false
	}
	cur := fileHash{size: fi.Size(), mtime: fi.ModTime().UnixNano()}
	if old, ok := w.hashes[f]; ok && old.size == cur.size && old.mtime == cur.mtime {
		seen[f] = old
		return old.sum, true
	}
	var data []byte
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(p)
		if err != nil {
			return "", false
		}
		data = []byte("link " + target)
	case fi.Mode().IsRegular():
		if data, err = os.ReadFile(p); err != nil {
			cur.sum = fmt.Sprintf("%d %d", cur.size, cur.mtime)
			seen[f] = cur
			return cur.sum, true
		}
	default:
		data = []byte(fi.Mode().String())
	}
	sum := sha256.Sum256(data)
	cur.sum = hex.EncodeToString(sum[:])
	seen[f] = cur
	return cur.sum, true
}

// build runs build on the first start and rebuild (falling back to build)
// on later restarts.
func (w *watcher) build(id string, rebuild bool) ([]byte, error) {
	command := w.cfg.Build
	if rebuild && w.cfg.Rebuild != "" {
		command = w.cfg.Rebuild
	}
	if command == "" {
		return nil, nil
	}
	cmd := exec.Command("sh", "-c", command)
	cmd.Dir = w.path
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: w.cred}
	cmd.Env = append(w.env(), "DGETT_BUILD=1", "DGETT_CACHE="+w.cache)
	t := time.Now()
	out, err := cmd.CombinedOutput()
	name := "build"
	if rebuild && w.cfg.Rebuild != "" {
		name = "rebuild"
	}
	w.logf(id, "%s %.1fs", name, time.Since(t).Seconds())
	return out, err
}

func (w *watcher) logf(id, format string, args ...any) {
	f, err := os.OpenFile(filepath.Join(logsDir, id+".log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "dgett: "+format+"\n", args...)
}

// launch starts a new generation of a watched app on its own socket. The
// current generation keeps running until the caller swaps it out.
func (w *watcher) launch(id, envFile string) (*gen, int64, error) {
	w.gens++
	sock := filepath.Join(watchRunDir, id, fmt.Sprintf("gen-%d.sock", w.gens))
	os.Remove(sock)
	os.Remove(w.report)
	os.MkdirAll(logsDir, 0o755)
	logf, err := os.OpenFile(filepath.Join(logsDir, id+".log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, 0, err
	}
	logStart, _ := logf.Seek(0, 2)

	if _, _, err := appDirs(w.app); err != nil {
		logf.Close()
		return nil, 0, err
	}
	vars, err := godotenv.Read(envFile)
	if err != nil {
		logf.Close()
		return nil, 0, fmt.Errorf("env file %s: %v", envFile, err)
	}
	env := w.env()
	for k, v := range vars {
		env = append(env, k+"="+v)
	}

	run := exec.Command("sh", "-c", w.cfg.Run)
	run.Dir = w.path
	run.Env = append(env, "DGETT_SOCKET="+sock, "DGETT_DATA="+w.data, "DGETT_CACHE="+w.cache, "DGETT_ENV="+os.DevNull, "DGETT_REPORT="+w.report, "DGETT_URL="+w.url)
	run.Stdout, run.Stderr = logf, logf
	run.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Credential: w.cred}
	if err := run.Start(); err != nil {
		logf.Close()
		return nil, 0, err
	}
	g := &gen{pid: run.Process.Pid, done: make(chan struct{}), sock: sock}
	go func() {
		run.Wait()
		logf.Close()
		close(g.done)
	}()
	return g, logStart, nil
}

// drain stops a generation that has been swapped out, letting it finish its
// in-flight requests first.
func (w *watcher) drain(g *gen) {
	killGroup(g.pid, g.done)
	os.Remove(g.sock)
	mu.Lock()
	for i, x := range w.draining {
		if x == g {
			w.draining = append(w.draining[:i], w.draining[i+1:]...)
			break
		}
	}
	mu.Unlock()
}

func newWatcher(req Request, cfg Config, uid int, app, url, id string) (*watcher, error) {
	u, err := user.LookupId(strconv.Itoa(uid))
	if err != nil {
		return nil, err
	}
	gid, _ := strconv.Atoi(u.Gid)
	var groups []uint32
	if ids, err := u.GroupIds(); err == nil {
		for _, g := range ids {
			if n, err := strconv.Atoi(g); err == nil {
				groups = append(groups, uint32(n))
			}
		}
	}
	if fi, err := os.Stat(req.Path); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("worktree %s not found", req.Path)
	}

	sockDir := filepath.Join(watchRunDir, id)
	if err := os.MkdirAll(watchRunDir, 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(sockDir, 0o750); err != nil {
		return nil, err
	}
	if err := os.Chown(sockDir, uid, int(appCred.Gid)); err != nil {
		return nil, err
	}
	if err := os.Chmod(sockDir, 0o750|os.ModeSetgid); err != nil {
		return nil, err
	}
	data := filepath.Join(watchDataDir, id)
	if err := os.MkdirAll(watchDataDir, 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(data, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chown(data, uid, gid); err != nil {
		return nil, err
	}
	cache := filepath.Join(cacheDir, id)
	if err := os.MkdirAll(cache, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chown(cache, uid, gid); err != nil {
		return nil, err
	}

	return &watcher{
		path:   req.Path,
		branch: req.Branch,
		config: req.Config,
		cfg:    cfg,
		app:    app,
		url:    url,
		uid:    uid,
		cred:   &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: groups},
		home:   u.HomeDir,
		name:   u.Username,
		data:   data,
		cache:  cache,
		report: filepath.Join(sockDir, "report"),
		quit:   make(chan struct{}),
	}, nil
}

func watchDeploy(req Request, cfg Config, uid int) Response {
	if !watched(cfg.Watch, req.Branch) {
		return Response{Error: fmt.Sprintf("branch %q is not in watch", req.Branch)}
	}
	r := req
	r.Dirty = false
	p, err := planRoutes(r, cfg)
	if err != nil {
		return Response{Error: err.Error()}
	}
	id := p.app + "--" + label(req.Branch)

	mu.Lock()
	old := deploys[id]
	running := false
	if old != nil {
		select {
		case <-old.done:
		default:
			running = true
		}
	}
	mu.Unlock()
	if old != nil && old.w != nil && running && old.w.path == req.Path && old.w.config == req.Config && old.w.uid == uid {
		mu.Lock()
		hosts := hostsOf(id)
		mu.Unlock()
		sort.Strings(hosts)
		var urls []string
		for _, h := range hosts {
			urls = append(urls, "https://"+h)
		}
		return Response{OK: true, URLs: urls}
	}
	if old != nil {
		stop(id)
	}

	w, err := newWatcher(req, cfg, uid, p.app, "https://"+p.hosts[0], id)
	if err != nil {
		return Response{Error: "watch: " + err.Error()}
	}
	if out, err := w.build(id, false); err != nil {
		unroute(id)
		return Response{Error: "build failed:\n" + string(out)}
	}
	w.last = w.sig()

	envFile := filepath.Join(envDir, p.app+".env")
	g, logStart, err := w.launch(id, envFile)
	if err != nil {
		unroute(id)
		return Response{Error: "start failed: " + err.Error()}
	}
	d := &Deploy{
		Commit:  id,
		PID:     g.pid,
		Started: time.Now(),
		Watch:   true,
		Branch:  req.Branch,
		Path:    req.Path,
		Socket:  g.sock,
		EnvFile: envFile,
		done:    g.done,
		w:       w,
	}
	mu.Lock()
	deploys[id] = d
	mu.Unlock()

	if err := waitSocket(d, time.Minute); err != nil {
		tail := logTail(id, logStart, 20)
		unroute(id)
		stop(id)
		if r, ok := readReport(w.report, p.app); ok && len(r.MissingEnv) > 0 {
			r.EnvFile = d.EnvFile
			return missingEnvError(r, p.app)
		}
		return Response{Error: "start failed: " + err.Error() + "\n" + tail}
	}
	readReport(w.report, p.app)

	urls, err := applyRoutes(d, p)
	if err != nil {
		stop(id)
		return Response{Error: err.Error()}
	}
	go w.loop(d)
	saveWatch(id, req, uid)
	return Response{OK: true, URLs: urls}
}

const watchesFile = "/var/lib/dgett/watches.json"

type savedWatch struct {
	Req Request `json:"req"`
	UID int     `json:"uid"`
}

var watchesMu sync.Mutex

func readWatches() map[string]savedWatch {
	m := map[string]savedWatch{}
	if data, err := os.ReadFile(watchesFile); err == nil {
		json.Unmarshal(data, &m)
	}
	return m
}

func writeWatches(m map[string]savedWatch) {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return
	}
	tmp := watchesFile + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err == nil {
		os.Rename(tmp, watchesFile)
	}
}

// saveWatch records a watch so it comes back after the daemon restarts.
func saveWatch(id string, req Request, uid int) {
	watchesMu.Lock()
	defer watchesMu.Unlock()
	m := readWatches()
	m[id] = savedWatch{Req: req, UID: uid}
	writeWatches(m)
}

func forgetWatch(id string) {
	watchesMu.Lock()
	defer watchesMu.Unlock()
	m := readWatches()
	if _, ok := m[id]; ok {
		delete(m, id)
		writeWatches(m)
	}
}

// restoreWatches restarts every watch that was running when the daemon last
// stopped. A watch that fails to come back stays saved and is retried on the
// next daemon start.
func restoreWatches() {
	watchesMu.Lock()
	m := readWatches()
	watchesMu.Unlock()
	for id, sw := range m {
		cfg, resp := parseConfig(sw.Req.Config)
		if resp != nil {
			log.Printf("restore %s: %s", id, resp.Error)
			continue
		}
		opMu.Lock()
		out := watchDeploy(sw.Req, cfg, sw.UID)
		opMu.Unlock()
		if !out.OK {
			log.Printf("restore %s: %s", id, out.Error)
			continue
		}
		log.Printf("restored %s: %s", id, strings.Join(out.URLs, " "))
	}
}

func (w *watcher) loop(d *Deploy) {
	id := d.Commit
	t := time.NewTicker(time.Second)
	defer t.Stop()
	paused := false
	// The first start ran the full build, so there is nothing to run final for
	// until a rebuild.
	finalized := true
	var quietSince time.Time
	var finalizing *finalRun
	defer func() {
		if finalizing != nil {
			finalizing.kill()
		}
	}()
	for {
		var finalDone chan struct{}
		if finalizing != nil {
			finalDone = finalizing.done
		}
		select {
		case <-w.quit:
			return
		case <-finalDone:
			s := finalizing
			finalizing = nil
			finalized = true
			// Like a rebuild, final may write files of its own; they are not
			// a change.
			w.last = w.sig()
			if s.err != nil {
				w.logf(id, "final build failed, keeping the rebuild:\n%s", s.out)
				w.hub.send("builderror", "final build failed:\n"+string(s.out))
				continue
			}
			w.logf(id, "final build %.1fs", time.Since(s.started).Seconds())
			w.swap(d)
			continue
		case <-t.C:
		}

		// Off the branch (a rebase or checkout detaches HEAD for a moment, or
		// the worktree is gone): keep serving the last good build and wait.
		// Only "dgett rm" stops a watch.
		if br, err := w.git("symbolic-ref", "--short", "-q", "HEAD"); err != nil || br != w.branch {
			if !paused {
				w.logf(id, "worktree %s is not on branch %s, pausing rebuilds", w.path, w.branch)
				paused = true
			}
			continue
		}
		if paused {
			w.logf(id, "worktree %s is back on branch %s, resuming", w.path, w.branch)
			paused = false
		}

		if w.sig() == w.last {
			if !finalized && finalizing == nil && time.Since(quietSince) >= finalAfter {
				s, err := w.final()
				if err != nil {
					w.logf(id, "final build failed: %v", err)
					finalized = true
				}
				finalizing = s
			}
			continue
		}
		if finalizing != nil {
			w.logf(id, "change detected, stopping final build")
			finalizing.kill()
			finalizing = nil
		}
		time.Sleep(300 * time.Millisecond)
		w.last = w.sig()
		w.logf(id, "change detected, rebuilding")
		started := time.Now()
		w.hub.send("building", fmt.Sprintf(`{"started":%d,"estimate":%d}`, started.UnixMilli(), w.lastRebuild.Milliseconds()))
		ok := w.restart(d, started)
		finalized = !ok || w.cfg.Final == ""
		quietSince = time.Now()
	}
}

// restart builds and starts a new generation while the current one keeps
// serving, then swaps traffic over and drains the old one. It reports
// whether the new generation is serving.
func (w *watcher) restart(d *Deploy, started time.Time) bool {
	id := d.Commit
	out, err := w.build(id, true)
	w.last = w.sig()
	if err != nil {
		w.logf(id, "build failed, keeping previous version:\n%s", out)
		w.hub.send("builderror", "build failed:\n"+string(out))
		return false
	}
	if !w.swap(d) {
		return false
	}
	w.lastRebuild = time.Since(started)
	return true
}

// swap starts a new generation from the working tree as it is built now,
// switches traffic to it and reloads the open pages.
func (w *watcher) swap(d *Deploy) bool {
	id := d.Commit
	g, logStart, err := w.launch(id, d.EnvFile)
	if err != nil {
		w.logf(id, "start failed: %v", err)
		w.hub.send("builderror", "start failed: "+err.Error())
		return false
	}
	if err := waitSocket(&Deploy{Socket: g.sock, done: g.done}, time.Minute); err != nil {
		tail := logTail(id, logStart, 20)
		killGroup(g.pid, g.done)
		os.Remove(g.sock)
		msg := "start failed: " + err.Error() + "\n" + tail
		if r, ok := readReport(w.report, w.app); ok && len(r.MissingEnv) > 0 {
			msg = "missing env keys in " + d.EnvFile + ": " + strings.Join(r.MissingEnv, ", ")
		}
		w.logf(id, "%s, keeping previous version", msg)
		w.hub.send("builderror", msg)
		return false
	}
	readReport(w.report, w.app)

	opMu.Lock()
	if w.closed() {
		opMu.Unlock()
		killGroup(g.pid, g.done)
		os.Remove(g.sock)
		return false
	}
	mu.Lock()
	old := &gen{pid: d.PID, done: d.done, sock: d.Socket}
	d.PID, d.done, d.Socket, d.Started = g.pid, g.done, g.sock, time.Now()
	w.draining = append(w.draining, old)
	mu.Unlock()
	opMu.Unlock()

	w.logf(id, "swapped to %s", filepath.Base(g.sock))
	w.hub.send("reload", "")
	go w.drain(old)
	return true
}

// finalAfter is how long a watched tree must stay unchanged after a rebuild
// before final runs.
const finalAfter = 5 * time.Second

// finalRun is a running final command: the slower, complete build that
// follows the quick rebuilds once the tree has been quiet for finalAfter.
type finalRun struct {
	pid     int
	started time.Time
	done    chan struct{}
	err     error
	out     []byte
}

// final starts the final command in the working tree, in its own process
// group so a change can stop it.
func (w *watcher) final() (*finalRun, error) {
	cmd := exec.Command("sh", "-c", w.cfg.Final)
	cmd.Dir = w.path
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Credential: w.cred}
	cmd.Env = append(w.env(), "DGETT_BUILD=1", "DGETT_CACHE="+w.cache)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.WaitDelay = 2 * time.Second
	s := &finalRun{started: time.Now(), done: make(chan struct{})}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	s.pid = cmd.Process.Pid
	go func() {
		s.err = cmd.Wait()
		s.out = out.Bytes()
		close(s.done)
	}()
	return s, nil
}

func (s *finalRun) kill() {
	killGroup(s.pid, s.done)
}
