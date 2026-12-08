package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

var hostnameRegexp = regexp.MustCompile(`hostname (\S+):`)

var domainRegexp = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

// stdio relays one request from stdin to the local daemon and its reply to
// stdout, so a client can reach this daemon over ssh.
func stdio() {
	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		fatal("daemon.not_running", "err", err)
	}
	go func() {
		io.Copy(conn, os.Stdin)
		conn.(*net.UnixConn).CloseWrite()
	}()
	io.Copy(os.Stdout, conn)
}

func printDeploy(r io.Reader, remote string) {
	var resp Response
	if err := json.NewDecoder(r).Decode(&resp); err != nil {
		fatal("daemon.no_reply", "err", err)
	}
	if !resp.OK {
		fmt.Fprintln(os.Stderr, resp.Error)
		if resp.Hint != "" {
			if remote != "" {
				resp.Hint = strings.ReplaceAll(resp.Hint, "dgett ", "dgett "+remote+" ")
			}
			fmt.Fprint(os.Stderr, resp.Hint)
		}
		if remote != "" && resp.EnvApp != "" {
			say("env.copy_hint", "remote", remote, "app", resp.EnvApp)
		}
		exit(1)
	}
	for _, u := range resp.URLs {
		fmt.Println(u)
	}
}

// remote handles "dgett <remote> [args...]" when <remote> is listed in the
// global config or the repo's .dgett. With no args it deploys HEAD there,
// otherwise it runs "dgett args..." on the remote.
func remote(rs remoteSet, name string, args []string) bool {
	rs.refuseConflict(name)
	def, ok := rs.defs[name]
	if !ok {
		return false
	}
	rs.refusePlaceholder(def)
	target := def.target
	if app, ok := strings.CutSuffix(args0(args), ".env"); ok && len(args) == 2 && args[1] == "--copy" {
		copyEnv(rs, def, app)
		return true
	}

	if len(args) > 0 {
		quoted := make([]string, len(args))
		for i, a := range args {
			quoted[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
		rs.ssh(def, os.Stdin, "dgett "+strings.Join(quoted, " "))
		return true
	}

	top := requireRepo()
	cfg, data := requireConfig(top)
	domain := strings.ToLower(cfg.Name)
	if !domainRegexp.MatchString(domain) {
		app := cfg.Name
		if app == "" {
			app = filepath.Base(top)
		}
		fatal("remote.bad_domain", "app", app, "name", appName(app))
	}

	dgst, clean, err := snapshot()
	if err != nil {
		log.Fatal(err)
	}
	if !clean {
		fatal("remote.dirty", "remote", name)
	}
	branch, _ := git(nil, "symbolic-ref", "--short", "-q", "HEAD")
	if branch == "" {
		fatal("remote.detached", "remote", name)
	}
	push := exec.Command("git", "push", "--quiet", target+":"+repoPath, dgst+":refs/dgett/"+dgst)
	var pushErr strings.Builder
	push.Stderr = &pushErr
	if err := push.Run(); err != nil {
		reason := err.Error()
		for _, l := range strings.Split(pushErr.String(), "\n") {
			if l = strings.TrimSpace(l); l != "" {
				reason = strings.TrimPrefix(strings.TrimPrefix(l, "ssh: "), "fatal: ")
				reason = hostnameRegexp.ReplaceAllString(reason, "hostname \033[1;31m$1\033[0m:")
				break
			}
		}
		if strings.Contains(pushErr.String(), "does not appear to be a git repository") {
			fatal("remote.missing_repo", "target", target, "path", repoPath)
		}
		say("remote.push_failed", "target", target, "reason", reason)
		rs.unreachable(def)
		exit(1)
	}

	cmd := exec.Command("ssh", target, "dgett --stdio")
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		log.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		log.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		log.Fatal(err)
	}
	json.NewEncoder(in).Encode(Request{
		Cmd:    "deploy",
		Commit: dgst,
		Config: data,
		Branch: branch,
		Repo:   filepath.Base(top),
		Domain: domain,
	})
	in.Close()
	printDeploy(stdout, name)
	cmd.Wait()
	return true
}

func args0(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

// copyEnv sends this machine's /etc/dgett/env/<app>.env to the remote.
func copyEnv(rs remoteSet, def remoteDef, app string) {
	target := def.target
	env := request(Request{Cmd: "envget", App: app}).Env
	path := filepath.Join(envDir, app+".env")
	if strings.TrimSpace(env) == "" {
		fatal("env.copy_empty", "path", path)
	}
	rs.ssh(def, strings.NewReader(env), "dgett "+app+".env --set")
	sayOut("env.copied", "path", path, "target", target)
}
