package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// Option is an action an app offers through "dgett opt", from an
// [options.<name>] table in its .dgett.
type Option struct {
	About string `toml:"about" json:"about,omitempty"`
	Args  string `toml:"args" json:"args,omitempty"`
	Run   string `toml:"run" json:"-"`
}

var optionRegexp = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

func validateOptions(options map[string]Option) *Response {
	for _, name := range optionNames(options) {
		if !optionRegexp.MatchString(name) {
			return &Response{Error: msg("config.bad_option_name", "name", name)}
		}
		if options[name].Run == "" {
			return &Response{Error: msg("config.option_run_required", "name", name)}
		}
	}
	return nil
}

func optionNames(options map[string]Option) []string {
	names := make([]string, 0, len(options))
	for name := range options {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// runtime is what an app was started with, for running its options alike.
type runtime struct {
	dir  string
	env  []string
	cred *syscall.Credential
}

// An option's output follows the Response in frames: a kind, a big-endian
// length and that many bytes. The exit code ends it.
const (
	frameOut  = 'o'
	frameErr  = 'e'
	frameExit = 'x'
)

const maxFrame = 1 << 20

type frameWriter struct {
	mu   *sync.Mutex
	w    io.Writer
	kind byte
}

func (f frameWriter) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for n := 0; n < len(p); {
		part := p[n:min(len(p), n+maxFrame)]
		head := binary.BigEndian.AppendUint32([]byte{f.kind}, uint32(len(part)))
		if _, err := f.w.Write(append(head, part...)); err != nil {
			return n, err
		}
		n += len(part)
	}
	return len(p), nil
}

// readFrames copies an option's output to out and errOut and returns its
// exit code.
func readFrames(r io.Reader, out, errOut io.Writer) (int, error) {
	var head [5]byte
	for {
		if _, err := io.ReadFull(r, head[:]); err != nil {
			return 0, err
		}
		n := binary.BigEndian.Uint32(head[1:])
		if n > maxFrame {
			return 0, errors.New("bad frame")
		}
		data := make([]byte, n)
		if _, err := io.ReadFull(r, data); err != nil {
			return 0, err
		}
		var err error
		switch head[0] {
		case frameOut:
			_, err = out.Write(data)
		case frameErr:
			_, err = errOut.Write(data)
		case frameExit:
			if len(data) != 1 {
				return 0, errors.New("bad frame")
			}
			return int(data[0]), nil
		default:
			return 0, errors.New("bad frame")
		}
		if err != nil {
			return 0, err
		}
	}
}

// runOption runs args[0] of the deployment id with the rest as its
// arguments, as the app's own user in the app's folder.
func runOption(conn net.Conn, id string, args []string) {
	enc := json.NewEncoder(conn)
	mu.Lock()
	d := deploys[id]
	var opt Option
	var rt runtime
	ok := d != nil && len(args) > 0
	if ok {
		opt, ok = d.Options[args[0]]
		rt = d.rt
	}
	mu.Unlock()
	if !ok {
		enc.Encode(Response{Error: msg("opt.gone", "option", strings.Join(args[:min(1, len(args))], ""))})
		return
	}

	var frames sync.Mutex
	cmd := exec.Command("sh", append([]string{"-c", opt.Run}, args...)...)
	cmd.Dir, cmd.Env = rt.dir, rt.env
	cmd.Stdout = frameWriter{&frames, conn, frameOut}
	cmd.Stderr = frameWriter{&frames, conn, frameErr}
	cmd.WaitDelay = 2 * time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Credential: rt.cred}

	frames.Lock() // nothing of the output before the Response
	if err := cmd.Start(); err != nil {
		frames.Unlock()
		enc.Encode(Response{Error: msg("run.failed", "err", err)})
		return
	}
	enc.Encode(Response{OK: true})
	frames.Unlock()

	done := make(chan struct{})
	go func() {
		// The client sends nothing more, so this returns when it is gone.
		io.Copy(io.Discard, conn)
		select {
		case <-done:
		default:
			killGroup(cmd.Process.Pid, done)
		}
	}()
	cmd.Wait()
	close(done)
	code := cmd.ProcessState.ExitCode()
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		code = 128 + int(ws.Signal())
	}
	frameWriter{&frames, conn, frameExit}.Write([]byte{byte(code)})
}

// noBinary refuses to write binary output to a terminal.
type noBinary struct{ w io.Writer }

func (b noBinary) Write(p []byte) (int, error) {
	if slices.Contains(p, 0) {
		say("opt.binary")
		exit(1)
	}
	return b.w.Write(p)
}

// optOut is where an option's output goes.
func optOut() io.Writer {
	var t syscall.Termios
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, os.Stdout.Fd(), syscall.TCGETS, uintptr(unsafe.Pointer(&t))); errno == 0 {
		return noBinary{os.Stdout}
	}
	return os.Stdout
}

func optTarget(d Deploy) string { return d.localName() + ":" + d.Branch }

// optDeploys returns the deployments with options that target names: an app,
// app:branch or app:branch:commit. An empty target names all. When it names
// no app it may be a host or how one begins, as "dog" for dog.example.com.
func optDeploys(target string, deploys []Deploy) []Deploy {
	var out []Deploy
	for _, d := range deploys {
		if len(d.Options) > 0 && (target == "" || target == d.localName() || target == optTarget(d) || target == rmTarget(d)) {
			out = append(out, d)
		}
	}
	if len(out) > 0 || target == "" {
		return out
	}
	for _, d := range deploys {
		if len(d.Options) > 0 && slices.ContainsFunc(d.Hosts, func(h string) bool { return strings.HasPrefix(h+".", target+".") }) {
			out = append(out, d)
		}
	}
	return out
}

func optList(ds []Deploy) (uses, abouts []string) {
	n := map[string]int{}
	for _, d := range ds {
		n[d.localName()]++
		n[optTarget(d)]++
	}
	for _, d := range ds {
		name := d.localName()
		if n[optTarget(d)] > 1 {
			name = rmTarget(d)
		} else if n[name] > 1 {
			name = optTarget(d)
		}
		for _, o := range optionNames(d.Options) {
			uses = append(uses, strings.TrimSpace(name+" "+o+" "+d.Options[o].Args))
			abouts = append(abouts, d.Options[o].About)
		}
	}
	return uses, abouts
}

// optCmd handles "dgett opt [app[:branch[:commit]] [option [args...]]]": it lists
// what apps offer, or runs one option.
func optCmd(args []string) {
	target := args0(args)
	ds := optDeploys(target, request(Request{Cmd: "ls"}).Deploys)
	if len(ds) == 0 {
		if target == "" {
			fatal("opt.none")
		}
		fatal("opt.none_for", "app", target)
	}
	uses, abouts := optList(ds)
	if len(args) < 2 {
		sayOut("opt.list", "use", uses, "about", abouts)
		return
	}
	if len(ds) > 1 {
		fatal("opt.pick_branch", "app", target, "targets", rmTargets(ds), "args", strings.Join(quoteAll(args[1:]), " "))
	}
	if _, ok := ds[0].Options[args[1]]; !ok {
		say("opt.unknown", "option", args[1], "use", uses)
		exit(2)
	}

	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		fatal("daemon.not_running", "err", err)
	}
	defer conn.Close()
	if err := json.NewEncoder(conn).Encode(Request{Cmd: "opt", Commit: ds[0].Commit, Args: args[1:]}); err != nil {
		fatal("daemon.send", "err", err)
	}
	// The Response is one line; frames follow it.
	r := bufio.NewReader(conn)
	line, err := r.ReadBytes('\n')
	if err != nil {
		fatal("daemon.no_reply", "err", err)
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		fatal("daemon.no_reply", "err", err)
	}
	if !resp.OK {
		die(errors.New(resp.Error))
	}
	code, err := readFrames(r, optOut(), os.Stderr)
	if err != nil {
		fatal("opt.cut_off", "err", err)
	}
	exit(code)
}
