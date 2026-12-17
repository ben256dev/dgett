package main

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// logCmd prints the log of the deployment at an ls index, following it
// while the deployment runs. The client reads the file itself, so a proc's
// log (0600, owned by whoever ran it) stays private to that user.
func logCmd(args []string) {
	if len(args) != 1 || !isPos(args[0]) {
		say("log.usage")
		exit(2)
	}
	pos, _ := strconv.Atoi(args[0])
	d, ok := find(func(d Deploy) bool { return d.Index == pos })
	if !ok {
		fatal("rm.no_index", "n", pos)
	}
	f, err := os.Open(filepath.Join(logsDir, d.Commit+".log"))
	if err != nil {
		die(err)
	}
	defer f.Close()
	for {
		if _, err := io.Copy(os.Stdout, f); err != nil {
			die(err)
		}
		if !d.Running {
			return
		}
		time.Sleep(250 * time.Millisecond)
		// Copy once more after it stops so the last lines are not lost.
		commit := d.Commit
		d, _ = find(func(d Deploy) bool { return d.Commit == commit })
	}
}

func find(match func(Deploy) bool) (Deploy, bool) {
	for _, d := range request(Request{Cmd: "ls"}).Deploys {
		if match(d) {
			return d, true
		}
	}
	return Deploy{}, false
}
