package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

// GlobalConfig is the optional per-user config, ~/.config/dgett/config.toml.
type GlobalConfig struct {
	Remotes map[string]string `toml:"remotes"`
	// Notify is a URL the daemon POSTs to when a "dgett <cmd>... &" ends.
	Notify string `toml:"notify"`
}

func globalConfigPath() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "dgett", "config.toml")
}

// tilde shortens a path under the home folder for display.
func tilde(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	if rest, ok := strings.CutPrefix(path, home+"/"); ok {
		return "~/" + rest
	}
	return path
}

func validateRemotes(file string, remotes map[string]string) *Response {
	for name, target := range remotes {
		if label(name) != name || name == "ls" || name == "rm" {
			return &Response{Error: msg("config.bad_remote_name", "file", file, "name", name)}
		}
		if target == "" || strings.HasPrefix(target, "-") {
			return &Response{Error: msg("config.bad_remote", "file", file, "name", name)}
		}
	}
	return nil
}

func parseGlobalConfig(raw, path string) (GlobalConfig, *Response) {
	var cfg GlobalConfig
	shown := tilde(path)
	md, err := toml.Decode(raw, &cfg)
	var perr toml.ParseError
	if errors.As(err, &perr) {
		return cfg, &Response{Error: msg("config.parse_error", "file", shown, "err", perr.ErrorWithPosition())}
	}
	if err != nil {
		return cfg, &Response{Error: msg("config.parse_error", "file", shown, "err", err)}
	}
	if extra := md.Undecoded(); len(extra) > 0 {
		return cfg, &Response{Error: msg("config.unknown_key", "file", shown, "key", extra[0].String())}
	}
	if cfg.Notify != "" && !strings.HasPrefix(cfg.Notify, "https://") && !strings.HasPrefix(cfg.Notify, "http://") {
		return cfg, &Response{Error: msg("config.bad_notify", "file", shown, "url", cfg.Notify)}
	}
	return cfg, validateRemotes(shown, cfg.Remotes)
}

// loadGlobal reads the global config, if any, and exits on a broken one.
func loadGlobal(path string) GlobalConfig {
	var cfg GlobalConfig
	if path == "" {
		return cfg
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg
	}
	cfg, resp := parseGlobalConfig(string(data), path)
	if resp != nil {
		fmt.Fprintln(os.Stderr, resp.Error)
		exit(1)
	}
	return cfg
}

// repoTop returns the top of the git repo in the current folder, without
// printing git's errors.
func repoTop() (string, bool) {
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(out)), true
}

// requireRepo exits with a hint when there is no repo to deploy.
func requireRepo() string {
	top, ok := repoTop()
	if !ok {
		fatal("no_repo")
	}
	return top
}

// requireConfig returns the repo's .dgett, or exits when there is none.
func requireConfig(top string) (Config, string) {
	data, _ := os.ReadFile(filepath.Join(top, ".dgett"))
	cfg, resp := parseConfig(string(data))
	if resp != nil {
		fmt.Fprintln(os.Stderr, resp.Error)
		fmt.Fprint(os.Stderr, resp.Hint)
		exit(1)
	}
	return cfg, string(data)
}

type remoteDef struct {
	name, target, file string
}

type remoteSet struct {
	defs       map[string]remoteDef
	conflicts  map[string][2]remoteDef // global, local
	globalPath string
	top        string  // repo top, "" outside a repo
	local      *Config // the repo's .dgett, nil without one
}

func mergeRemotes(global map[string]string, globalFile string, local map[string]string, localFile string) (map[string]remoteDef, map[string][2]remoteDef) {
	defs := map[string]remoteDef{}
	conflicts := map[string][2]remoteDef{}
	for name, target := range global {
		defs[name] = remoteDef{name, target, globalFile}
	}
	for name, target := range local {
		l := remoteDef{name, target, localFile}
		if g, ok := defs[name]; ok && g.target != target {
			conflicts[name] = [2]remoteDef{g, l}
			delete(defs, name)
			continue
		}
		if _, ok := conflicts[name]; !ok {
			if _, ok := defs[name]; !ok {
				defs[name] = l
			}
		}
	}
	return defs, conflicts
}

// loadRemotes reads the global config and the repo's .dgett, if any, and
// exits on a broken one.
func loadRemotes() remoteSet {
	rs := remoteSet{globalPath: globalConfigPath()}
	global := loadGlobal(rs.globalPath)
	var localRemotes map[string]string
	localFile := ""
	if top, ok := repoTop(); ok {
		rs.top = top
		localFile = filepath.Join(top, ".dgett")
		if data, err := os.ReadFile(localFile); err == nil {
			cfg, resp := parseConfig(string(data))
			if resp != nil {
				fmt.Fprintln(os.Stderr, resp.Error)
				exit(1)
			}
			rs.local = &cfg
			localRemotes = cfg.Remotes
		}
	}
	rs.defs, rs.conflicts = mergeRemotes(global.Remotes, tilde(rs.globalPath), localRemotes, tilde(localFile))
	return rs
}

func remoteEntry(name, target string) string {
	return "remotes = { " + name + " = " + strconv.Quote(target) + " }"
}

// refuseConflict exits when name is defined differently in the global
// config and the repo's .dgett.
func (rs remoteSet) refuseConflict(name string) {
	c, ok := rs.conflicts[name]
	if !ok {
		return
	}
	g, l := c[0], c[1]
	fatal("remote.conflict", "name", name,
		"global_target", g.target, "global_file", g.file, "global_entry", remoteEntry(name, g.target),
		"local_target", l.target, "local_file", l.file, "local_entry", remoteEntry(name, l.target))
}

func (rs remoteSet) names() []string {
	var out []string
	for name := range rs.defs {
		out = append(out, name)
	}
	for name := range rs.conflicts {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// printRemotes lists every remote and the file it comes from.
func (rs remoteSet) printRemotes() {
	var names, targets, files, marks []string
	add := func(d remoteDef, mark string) {
		names = append(names, d.name)
		targets = append(targets, d.target)
		files = append(files, d.file)
		marks = append(marks, mark)
	}
	for _, name := range rs.names() {
		if c, ok := rs.conflicts[name]; ok {
			for _, d := range c {
				add(d, msg("remote.list.conflict"))
			}
			continue
		}
		add(rs.defs[name], "")
	}
	say("remote.list", "name", names, "target", targets, "file", files, "mark", marks)
}

// unknownRemote explains a command that is neither built in nor a remote.
func (rs remoteSet) unknownRemote(cmd string) {
	var close []string
	for _, name := range rs.names() {
		if editDistance(cmd, name) <= max(1, len([]rune(cmd))/3) {
			close = append(close, name)
		}
	}
	if len(close) > 0 {
		say("remote.did_you_mean", "names", strings.Join(close, " or "), "close", close)
		fmt.Fprintln(os.Stderr)
		rs.printRemotes()
		return
	}
	say("remote.unknown", "cmd", cmd)
	fmt.Fprintln(os.Stderr)
	switch {
	case len(rs.defs)+len(rs.conflicts) > 0:
		rs.printRemotes()
	case rs.local != nil:
		say("remote.none_local", "global", tilde(rs.globalPath))
	default:
		say("remote.none", "global", tilde(rs.globalPath))
	}
	fmt.Fprintln(os.Stderr)
	add := cmd + ` = "user@host"`
	if rs.local != nil {
		say("remote.add_local", "table", tableWith(rs.local.Remotes, add))
	}
	say("remote.add_global", "table", tableWith(rs.global(), add), "global", tilde(rs.globalPath))
}

// global returns the remotes defined in the global config.
func (rs remoteSet) global() map[string]string {
	out := map[string]string{}
	for _, d := range rs.defs {
		if d.file == tilde(rs.globalPath) {
			out[d.name] = d.target
		}
	}
	for _, c := range rs.conflicts {
		out[c[0].name] = c[0].target
	}
	return out
}

// isCommand reports whether arg is something dgett itself understands, so
// that "dgett <name> <arg>" was meant to run it on a remote called name.
func isCommand(arg string) bool {
	switch arg {
	case "ls", "rm", "log", "-h", "--help", "basic.dgett", "full.dgett", "config.toml":
		return true
	}
	return strings.HasSuffix(arg, ".env") && len(arg) > len(".env")
}

// unknownRemoteArgs explains "dgett <name> <args>" when name is not a remote.
// Running commands on a remote needs no repo, so the fix is a global remote.
func (rs remoteSet) unknownRemoteArgs(name string, args []string) {
	say("remote.unknown_args", "name", name)
	fmt.Fprintln(os.Stderr)
	rest := strings.Join(quoteAll(args), " ")
	var close []string
	for _, n := range rs.names() {
		if editDistance(name, n) <= max(1, len([]rune(name))/3) {
			close = append(close, n)
		}
	}
	if len(close) > 0 {
		say("remote.did_you_mean_args", "names", strings.Join(close, " or "), "close", close, "pipe", pipeHint(), "rest", rest, "cmd", args[0])
		fmt.Fprintln(os.Stderr)
	}
	if len(rs.defs)+len(rs.conflicts) > 0 {
		rs.printRemotes()
		fmt.Fprintln(os.Stderr)
	}
	say("remote.add_global", "table", tableWith(rs.global(), name+` = "user@host"`), "global", tilde(rs.globalPath))
}

func tableWith(remotes map[string]string, add string) string {
	keys := make([]string, 0, len(remotes))
	for name := range remotes {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	var entries []string
	for _, name := range keys {
		entries = append(entries, name+" = "+strconv.Quote(remotes[name]))
	}
	entries = append(entries, add)
	return "remotes = { " + strings.Join(entries, ", ") + " }"
}

const placeholderTarget = "user@host"

// pathOf returns the file a remote is defined in.
func (rs remoteSet) pathOf(d remoteDef) string {
	if d.file == tilde(rs.globalPath) {
		return rs.globalPath
	}
	return filepath.Join(rs.top, ".dgett")
}

// pointAt prints the line of path that sets the remote's target, with the
// target underlined, in the style of the TOML parse errors.
func pointAt(path string, d remoteDef) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for i, line := range strings.Split(string(data), "\n") {
		col := -1
		for _, q := range []string{strconv.Quote(d.target), "'" + d.target + "'"} {
			if c := strings.Index(line, q); c >= 0 && strings.Contains(line[:c], d.name) {
				col = c
				break
			}
		}
		if col < 0 {
			continue
		}
		prefix := fmt.Sprintf("%7d | ", i+1)
		fmt.Fprintf(os.Stderr, "\n%s%s\n", prefix, line)
		fmt.Fprintf(os.Stderr, "%s\033[1;31m%s\033[0m\n", strings.Repeat(" ", len(prefix)+col), strings.Repeat("^", len(d.target)+2))
		return
	}
}

// refusePlaceholder exits when a remote still has the template's target.
func (rs remoteSet) refusePlaceholder(d remoteDef) {
	if d.target != placeholderTarget {
		return
	}
	say("remote.placeholder", "name", d.name, "file", d.file, "target", d.target)
	pointAt(rs.pathOf(d), d)
	exit(1)
}

// unreachable explains an ssh failure (exit status 255) by pointing at
// where the remote is defined.
func (rs remoteSet) unreachable(d remoteDef) {
	say("remote.unreachable", "name", d.name, "file", d.file)
	pointAt(rs.pathOf(d), d)
}

// ssh runs a command on the remote with the terminal attached, and exits
// with the remote's status when it fails.
func (rs remoteSet) ssh(d remoteDef, stdin io.Reader, command string) {
	cmd := exec.Command("ssh", d.target, command)
	cmd.Stdin, cmd.Stdout = stdin, os.Stdout
	if strings.HasPrefix(command, "dgett 'opt'") {
		cmd.Stdout = optOut()
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		log.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		exit(1)
	}
	// Commands the remote suggests must run there too.
	lines := bufio.NewScanner(stderr)
	for lines.Scan() {
		fmt.Fprintln(os.Stderr, viaRemote(lines.Text(), d.name))
	}
	if err := cmd.Wait(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			if exitErr.ExitCode() == 255 {
				rs.unreachable(d)
			}
			exit(exitErr.ExitCode())
		}
		fmt.Fprintln(os.Stderr, err)
		exit(1)
	}
}

// viaRemote rewrites the dgett commands in s to run on remote.
func viaRemote(s, remote string) string {
	return strings.ReplaceAll(s, "dgett ", "dgett "+remote+" ")
}
