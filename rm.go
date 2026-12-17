package main

import (
	"strconv"
	"strings"
)

func rmTarget(d Deploy) string {
	if d.Watch {
		return d.localName() + ":" + d.Branch + ":watch"
	}
	return d.localName() + ":" + d.Branch + ":" + d.Commit[:7]
}

func shellQuote(s string) string {
	if strings.ContainsAny(s, "'\"$`\\!&;()<>|*?[]{}~ ") {
		return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
	}
	return s
}

// quoteAll shell-quotes targets for "dgett rm" hints.
func quoteAll(targets []string) []string {
	out := make([]string, len(targets))
	for i, t := range targets {
		out[i] = shellQuote(t)
	}
	return out
}

func rmTargets(ds []Deploy) []string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = shellQuote(rmTarget(d))
	}
	return out
}

func rmDeploy(d Deploy) {
	request(Request{Cmd: "rm", Commit: d.Commit})
	sayOut("rm.removed", "target", rmTarget(d))
}

func whichCommit(arg string, ds []Deploy, all string) {
	if all == "" {
		say("rm.ambiguous", "arg", arg, "n", len(ds), "targets", rmTargets(ds))
	} else {
		say("rm.pick_commit", "arg", arg, "n", len(ds), "targets", rmTargets(ds), "all", []string{shellQuote(all)})
	}
	exit(1)
}

func noMatch(arg string, ds []Deploy, branches []string) {
	switch {
	case len(ds) > 0:
		say("rm.no_match", "arg", arg, "targets", rmTargets(ds))
	case len(branches) > 0:
		say("rm.no_match", "arg", arg, "targets", quoteAll(branches))
	default:
		say("rm.no_match.none", "arg", arg)
	}
	exit(1)
}

func branchesOf(deploys []Deploy, name string) []string {
	var out []string
	seen := map[string]bool{}
	for _, d := range deploys {
		t := d.localName() + ":" + d.Branch
		if d.localName() == name && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

func isPos(arg string) bool {
	if arg == "" || len(arg) >= 4 {
		return false
	}
	for _, c := range arg {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func rmCmd(args []string) {
	if len(args) == 0 {
		say("rm.usage")
		exit(2)
	}
	if allPos(args) {
		pos := make([]int, len(args))
		for i, a := range args {
			pos[i], _ = strconv.Atoi(a)
		}
		for _, d := range request(Request{Cmd: "rmpos", Pos: pos}).Deploys {
			sayOut("rm.removed", "target", rmTarget(d))
		}
		return
	}
	deploys := request(Request{Cmd: "ls"}).Deploys

	for _, arg := range args {
		if isPos(arg) {
			confirmPositions(args, deploys)
		}
	}

	var targets []Deploy
	seen := map[string]bool{}
	for _, arg := range args {
		for _, d := range resolve(arg, deploys) {
			if !seen[d.Commit] {
				seen[d.Commit] = true
				targets = append(targets, d)
			}
		}
	}
	for _, d := range targets {
		rmDeploy(d)
	}
}

// confirmPositions translates ls indexes mixed with names into explicit
// names and asks the user to run the explicit command instead.
func confirmPositions(args []string, deploys []Deploy) {
	var names []string
	for _, arg := range args {
		if !isPos(arg) {
			resolve(arg, deploys)
			names = append(names, arg)
			continue
		}
		pos, _ := strconv.Atoi(arg)
		found := false
		for _, d := range deploys {
			if d.Index == pos {
				names = append(names, rmTarget(d))
				found = true
				break
			}
		}
		if !found {
			fatal("rm.no_index", "n", pos)
		}
	}
	fatal("rm.confirm", "names", strings.Join(names, ", "), "args", strings.Join(quoteAll(names), " "))
}

// resolve returns the deployments one rm argument names, or exits with
// suggestions when it names none or is ambiguous.
func resolve(arg string, deploys []Deploy) []Deploy {
	name, rest, qualified := strings.Cut(arg, ":")
	if !qualified {
		var matches []Deploy
		for _, d := range deploys {
			if !d.Watch && strings.HasPrefix(d.Commit, arg) {
				matches = append(matches, d)
			}
		}
		switch len(matches) {
		case 0:
			if branches := branchesOf(deploys, name); len(branches) > 0 {
				fatal("rm.pick_branch", "name", name, "targets", quoteAll(branches))
			}
			noMatch(arg, nil, nil)
		case 1:
			return matches
		default:
			whichCommit(arg, matches, "")
		}
	}

	branch, dgst, _ := strings.Cut(rest, ":")
	var onBranch []Deploy
	for _, d := range deploys {
		if d.localName() == name && d.Branch == branch {
			onBranch = append(onBranch, d)
		}
	}
	if len(onBranch) == 0 {
		noMatch(arg, nil, branchesOf(deploys, name))
	}

	switch dgst {
	case "":
		if len(onBranch) > 1 {
			whichCommit(arg, onBranch, name+":"+branch+":*")
		}
		return onBranch
	case "*":
		return onBranch
	}
	var matches []Deploy
	for _, d := range onBranch {
		if (d.Watch && dgst == "watch") || (!d.Watch && strings.HasPrefix(d.Commit, dgst)) {
			matches = append(matches, d)
		}
	}
	switch len(matches) {
	case 0:
		noMatch(arg, onBranch, nil)
	case 1:
		return matches
	default:
		whichCommit(arg, matches, "")
	}
	return nil
}

func allPos(args []string) bool {
	for _, a := range args {
		if !isPos(a) {
			return false
		}
	}
	return len(args) > 0
}
