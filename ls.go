package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

var lsHeaders = []string{"id", "name", "branch", "commit", "status", "uptime", "pid", "env", "host"}

func lsCmd() {
	resp := request(Request{Cmd: "ls", Index: true})
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "dgett"
	}
	headers, rows := lsOptions(resp.Deploys, lsHeaders, lsRows(resp.Deploys, time.Now()))
	for _, row := range rows {
		linkHosts(&row[len(row)-1])
	}
	fmt.Print(renderTable(host, headers, rows))
	sayOut("ls.footer", "caddyfile", caddyfile, "caddy_dir", caddyDir)
}

// lsOptions adds a column with the options of each app, before the hosts,
// when any app has some.
func lsOptions(deploys []Deploy, headers []string, rows [][]cell) ([]string, [][]cell) {
	if len(optDeploys("", deploys)) == 0 {
		return headers, rows
	}
	at := len(headers) - 1
	for i, d := range deploys {
		opt := cell{"-", style("ls.none")}
		if len(d.Options) > 0 {
			opt = cell{strings.Join(optionNames(d.Options), " "), style("ls.opt")}
		}
		rows[i] = slices.Insert(rows[i], at, opt)
	}
	return slices.Insert(slices.Clone(headers), at, "opt"), rows
}

// uptime formats a duration like pm2: 45s, 12m, 3h, 6d.
func uptime(d time.Duration) string {
	switch {
	case d < 0:
		return "0s"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d/time.Second))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}
	return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
}

// envState reports whether an app's env file is missing, empty or set.
func envState(path string) string {
	fi, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "missing"
	case err != nil:
		return ""
	case fi.Size() == 0:
		return "empty"
	}
	return "ok"
}

func lsRows(deploys []Deploy, now time.Time) [][]cell {
	dash := cell{"-", style("ls.none")}
	rows := make([][]cell, 0, len(deploys))
	colors := map[string]string{}
	for i, d := range deploys {
		name, branch := d.localName(), d.Branch

		index := dash
		if d.Index >= 0 {
			index = cell{strconv.Itoa(d.Index), style("ls.index")}
		}

		if _, ok := colors[name]; !ok {
			colors[name] = nameColor(len(colors))
		}
		nameCell := cell{name, colors[name]}
		branchCell := cell{branch, ""}
		if i > 0 && deploys[i-1].localName() == name && deploys[i-1].Branch == branch {
			branchCell.style = style("ls.same")
		}

		commit := cell{d.Commit[:min(7, len(d.Commit))], ""}
		if d.Watch {
			commit = cell{"watch", style("ls.watch")}
		}
		if d.Proc {
			commit = cell{"proc", style("ls.proc")}
		}

		status := cell{"stopped", style("ls.stopped")}
		switch {
		case d.Null:
			status = cell{"null", style("ls.null")}
		case d.Running && d.Proc && d.Stderr:
			status = cell{"running", style("ls.erroring")}
		case d.Running:
			status = cell{"running", style("ls.running")}
		case d.Proc && d.Signal != "":
			status = cell{"killed", style("ls.failed")}
		case d.Proc && d.Exit == 0:
			status = cell{"exited", style("ls.exited")}
		case d.Proc:
			status = cell{"failed " + strconv.Itoa(d.Exit), style("ls.failed")}
		}

		up := cell{uptime(now.Sub(d.Started)), ""}
		if d.Proc && !d.Running && !d.Ended.IsZero() {
			up.text = uptime(d.Ended.Sub(d.Started))
		}
		if !d.Running || d.Null {
			up.style = style("ls.idle")
		}

		pid := cell{strconv.Itoa(d.PID), ""}
		if d.Null {
			pid = dash
		}

		env := dash
		switch d.EnvState {
		case "ok":
			env = cell{"ok", style("ls.env.ok")}
		case "empty":
			env = cell{"empty", style("ls.env.empty")}
		case "missing":
			env = cell{"missing", style("ls.env.missing")}
		}

		rows = append(rows, []cell{index, nameCell, branchCell, commit, status, up, pid, env, hostsCell(d)})
	}
	return rows
}

// linkHosts makes each host in a hosts cell a clickable https link, styled
// ls.link on top of the cell's own style.
func linkHosts(c *cell) {
	if c.text == "-" {
		return
	}
	hosts := strings.Fields(c.text)
	for i, h := range hosts {
		hosts[i] = hyperlink("https://"+h, style("ls.link")+h+reset+c.style)
	}
	c.text = strings.Join(hosts, " ")
}

// hostsCell lists a deploy's hosts. Hosts named after the commit or branch
// are plain; any other host, such as the bare app host, is ls.host, but the
// cell holds one style, so it is ls.host when the bare host is among them.
func hostsCell(d Deploy) cell {
	if len(d.Hosts) == 0 {
		return cell{"-", style("ls.none")}
	}
	hosts := cell{strings.Join(d.Hosts, " "), ""}
	for _, h := range d.Hosts {
		if !strings.HasPrefix(h, d.Commit[:min(7, len(d.Commit))]+".") && !strings.HasPrefix(h, label(d.Branch)+".") {
			hosts.style = style("ls.host")
		}
	}
	return hosts
}

// nameColor is the nth color of the ls.name.N palette, wrapping around.
func nameColor(n int) string {
	size := 0
	for {
		if _, ok := styles["ls.name."+strconv.Itoa(size)]; !ok {
			break
		}
		size++
	}
	if size == 0 {
		return ""
	}
	return style("ls.name." + strconv.Itoa(n%size))
}
