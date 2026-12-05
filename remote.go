package main

import (
	"encoding/json"
	"errors"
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
		log.Fatal("daemon not running: ", err)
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
		log.Fatal("no reply from daemon: ", err)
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
			fmt.Fprintf(os.Stderr, "\033[38;5;136m%-*s# copy this machine's %s.env\033[0m\n", 41+len(remote), "dgett "+remote+" "+resp.EnvApp+".env --copy", resp.EnvApp)
		}
		os.Exit(1)
	}
	for _, u := range resp.URLs {
		fmt.Println(u)
	}
}

// remote handles "dgett <remote> [args...]" when <remote> is listed in the
// repo's .dgett. With no args it deploys HEAD there, otherwise it runs
// "dgett args..." on the remote.
func remote(name string, args []string) bool {
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return false
	}
	top := strings.TrimSpace(string(out))
	data, err := os.ReadFile(filepath.Join(top, ".dgett"))
	if err != nil {
		return false
	}
	cfg, resp := parseConfig(string(data))
	if resp != nil {
		fmt.Fprintln(os.Stderr, resp.Error)
		os.Exit(1)
	}
	target, ok := cfg.Remotes[name]
	if !ok {
		return false
	}
	if app, ok := strings.CutSuffix(args0(args), ".env"); ok && len(args) == 2 && args[1] == "--copy" {
		copyEnv(app, target)
		return true
	}

	if len(args) > 0 {
		quoted := make([]string, len(args))
		for i, a := range args {
			quoted[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
		cmd := exec.Command("ssh", target, "dgett "+strings.Join(quoted, " "))
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				os.Exit(exit.ExitCode())
			}
			log.Fatal(err)
		}
		return true
	}

	domain := strings.ToLower(cfg.Name)
	if !domainRegexp.MatchString(domain) {
		app := cfg.Name
		if app == "" {
			app = filepath.Base(top)
		}
		fmt.Fprintf(os.Stderr, "\033[1;31m\"name = %s\"\033[0m can only work for local deployments\n", app)
		fmt.Fprintln(os.Stderr, "for remote deployments use a valid domain name\n")

		fmt.Fprintf(os.Stderr, "\033[38;5;136m")
		fmt.Fprintf(os.Stderr, "%-40s# add \".net\", \".dev\", \".org\", ... to .dgett\n", `name = "`+appName(app)+`.com"`)
		fmt.Fprintf(os.Stderr, "\033[0m")
		os.Exit(1)
	}

	dgst, clean, err := snapshot()
	if err != nil {
		log.Fatal(err)
	}
	if !clean {
		fmt.Fprintf(os.Stderr, "dirty working directory, stash or commit your work before deploying\n")
		fmt.Fprintf(os.Stderr, "\033[38;5;136m")
		fmt.Fprintf(os.Stderr, "\ngit stash && dgett %s\n", name)
		fmt.Fprintf(os.Stderr, "\033[0m")
		os.Exit(1)
	}
	branch, _ := git(nil, "symbolic-ref", "--short", "-q", "HEAD")
	if branch == "" {
		fmt.Fprintln(os.Stderr, "detached HEAD, "+name+" only takes branches")
		os.Exit(1)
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
			fmt.Fprintf(os.Stderr, "\033[94m%s\033[0m is missing \033[1;31m%s\033[0m\n", target, repoPath)
			fmt.Fprintf(os.Stderr, "\n\033[38;5;136m%-40s# follow \"Permissions and Setup\" in README\033[0m\n", "ssh "+target)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "push to \033[94m%s\033[0m failed:\n%s\n", target, reason)
		fmt.Fprintf(os.Stderr, "\n\033[38;5;136m%-40s# invalid remote in .dgett\033[0m\n", name+` = "`+target+`"`)
		os.Exit(1)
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
		Config: string(data),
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
func copyEnv(app, target string) {
	env := request(Request{Cmd: "envget", App: app}).Env
	path := filepath.Join(envDir, app+".env")
	if strings.TrimSpace(env) == "" {
		fmt.Fprintf(os.Stderr, "\033[94m%s\033[0m is empty on this machine, nothing to copy\n", path)
		os.Exit(1)
	}
	cmd := exec.Command("ssh", target, "dgett "+app+".env --set")
	cmd.Stdin = strings.NewReader(env)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		os.Exit(1)
	}
	fmt.Printf("copied \033[94m%s\033[0m to \033[94m%s\033[0m\n", path, target)
}
