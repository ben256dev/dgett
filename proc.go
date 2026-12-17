package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// backgrounded reports whether the shell started dgett with "&": the
// terminal's foreground process group is not dgett's own.
func backgrounded() bool {
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return false
	}
	defer tty.Close()
	var fg int32
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, tty.Fd(), syscall.TIOCGPGRP, uintptr(unsafe.Pointer(&fg))); errno != 0 {
		return false
	}
	return isBackground(int(fg), syscall.Getpgrp())
}

func isBackground(fg, own int) bool {
	return fg > 0 && own > 0 && fg != own
}

// runCmd hands args to the daemon to run in the background.
func runCmd(args []string) {
	path, err := exec.LookPath(args[0])
	if err != nil {
		say("run.not_found", "cmd", args[0])
		exit(127)
	}
	if path, err = filepath.Abs(path); err != nil {
		die(err)
	}
	dir, err := os.Getwd()
	if err != nil {
		die(err)
	}
	// Nothing is printed on success: the shell has already drawn its next
	// prompt, so output here would leave the terminal looking stuck.
	// "echo ntfy | dgett <cmd>... &" POSTs to the global notify URL when
	// the command ends.
	notify := ""
	if lines := stdinLines(); len(lines) > 0 {
		for _, f := range lines {
			if len(f) != 1 || f[0] != "ntfy" {
				say("plumbing.unknown", "cmd", strings.Join(f, " "))
				exit(2)
			}
		}
		path := globalConfigPath()
		if notify = loadGlobal(path).Notify; notify == "" {
			say("config.no_notify", "file", tilde(path))
			exit(1)
		}
	}
	request(Request{Cmd: "run", Args: append([]string{path}, args[1:]...), Dir: dir, Environ: os.Environ(), Notify: notify})
}

func die(err error) {
	fmt.Fprintln(os.Stderr, err)
	exit(1)
}

func procLog(id string) string {
	return filepath.Join(logsDir, id+".log")
}

// userCred is the credential to run a process as the user uid.
func userCred(uid int) (*syscall.Credential, *user.User, error) {
	u, err := user.LookupId(strconv.Itoa(uid))
	if err != nil {
		return nil, nil, err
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
	return &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: groups}, u, nil
}

// procStart runs req.Args as uid in req.Dir and tracks it until dgett rm.
func procStart(req Request, uid int) Response {
	if len(req.Args) == 0 || !filepath.IsAbs(req.Args[0]) {
		return Response{Error: msg("run.not_found", "cmd", strings.Join(req.Args, " "))}
	}
	if fi, err := os.Stat(req.Dir); !filepath.IsAbs(req.Dir) || err != nil || !fi.IsDir() {
		return Response{Error: msg("run.bad_dir", "dir", req.Dir)}
	}
	cred, _, err := userCred(uid)
	if err != nil {
		return Response{Error: msg("run.failed", "err", err)}
	}

	b := make([]byte, 20)
	rand.Read(b)
	id := hex.EncodeToString(b)

	os.MkdirAll(logsDir, 0o755)
	logf, err := os.OpenFile(procLog(id), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return Response{Error: msg("deploy.log_file", "err", err)}
	}
	logf.Chown(uid, int(cred.Gid))
	cmdline := strings.Join(req.Args, " ")
	fmt.Fprintf(logf, "dgett: %s\n", cmdline)

	d := &Deploy{
		Commit: id,
		App:    filepath.Base(req.Args[0]),
		Branch: filepath.Base(req.Dir),
		Proc:   true,
		Cmd:    cmdline,
		Index:  -1,
		done:   make(chan struct{}),
	}

	run := exec.Command(req.Args[0], req.Args[1:]...)
	run.Dir = req.Dir
	run.Env = req.Environ
	run.Stdout, run.Stderr = logf, &stderrFlag{logf, d}
	// Children left holding stderr must not keep the command running.
	run.WaitDelay = 2 * time.Second
	run.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Credential: cred}
	if err := run.Start(); err != nil {
		logf.Close()
		os.Remove(procLog(id))
		return Response{Error: msg("run.failed", "err", err)}
	}
	d.PID, d.Started = run.Process.Pid, time.Now()

	mu.Lock()
	deploys[id] = d
	c := *d
	mu.Unlock()

	go func() {
		run.Wait()
		st := run.ProcessState
		mu.Lock()
		d.Ended = time.Now()
		d.Exit = st.ExitCode()
		if ws, ok := st.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			d.Signal = ws.Signal().String()
		}
		c := *d
		mu.Unlock()
		close(d.done)
		if req.Notify != "" {
			if err := notify(req.Notify, c); err != nil {
				fmt.Fprintf(logf, "dgett: notify failed: %v\n", err)
			}
		}
		logf.Close()
	}()

	return Response{OK: true, Deploys: []Deploy{c}}
}

// stderrFlag writes a command's stderr to its log and marks it as having
// written to stderr.
type stderrFlag struct {
	w io.Writer
	d *Deploy
}

func (s *stderrFlag) Write(p []byte) (int, error) {
	mu.Lock()
	s.d.Stderr = true
	mu.Unlock()
	return s.w.Write(p)
}

var notifyClient = &http.Client{Timeout: 10 * time.Second}

// notify POSTs how a proc ended to url. Only the program name, exit and
// host are sent, never its arguments or output: an ntfy topic is readable
// by anyone who knows its name.
func notify(url string, d Deploy) error {
	how := "exited " + strconv.Itoa(d.Exit)
	if d.Signal != "" {
		how = d.Signal
	}
	host, _ := os.Hostname()
	resp, err := notifyClient.Post(url, "text/plain", strings.NewReader(d.App+" "+how+" on "+host))
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s", resp.Status)
	}
	return nil
}
