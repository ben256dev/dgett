package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "protocol.file.allow=always"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func initRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, dir, "init", "-q", "-b", "main")
}

func commitAll(t *testing.T, dir string) {
	t.Helper()
	run(t, dir, "add", "-A")
	run(t, dir, "commit", "-q", "-m", "c")
}

// newLib makes a repo with a plain file, an executable and a symlink.
func newLib(t *testing.T, dir string) {
	initRepo(t, dir)
	write(t, filepath.Join(dir, "file.txt"), "hello\n", 0o644)
	write(t, filepath.Join(dir, "run.sh"), "#!/bin/sh\n", 0o755)
	if err := os.Symlink("file.txt", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	commitAll(t, dir)
}

// newApp makes an app repo with lib as a submodule at "lib".
func newApp(t *testing.T, root string) (app, lib string) {
	lib = filepath.Join(root, "lib")
	app = filepath.Join(root, "app")
	newLib(t, lib)
	initRepo(t, app)
	write(t, filepath.Join(app, "main.txt"), "app\n", 0o644)
	run(t, app, "submodule", "add", "-q", lib, "lib")
	commitAll(t, app)
	return app, lib
}

func snap(t *testing.T, dir string) (string, bool) {
	t.Helper()
	wd, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(wd)
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	commit, clean, err := snapshot()
	if err != nil {
		t.Fatal(err)
	}
	return commit, clean
}

func lsTree(t *testing.T, dir, commit string) map[string]string {
	modes := map[string]string{}
	for _, l := range strings.Split(run(t, dir, "ls-tree", "-r", commit), "\n") {
		meta, path, _ := strings.Cut(l, "\t")
		modes[path] = strings.Fields(meta)[0]
	}
	return modes
}

func checkLib(t *testing.T, tree map[string]string, prefix string) {
	t.Helper()
	want := map[string]string{"file.txt": "100644", "run.sh": "100755", "link": "120000"}
	for f, mode := range want {
		if got := tree[prefix+f]; got != mode {
			t.Errorf("%s%s: mode %q, want %q", prefix, f, got, mode)
		}
	}
	if m := tree[strings.TrimSuffix(prefix, "/")]; m == "160000" {
		t.Errorf("%s is still a gitlink", prefix)
	}
}

func noTmpRefs(t *testing.T, dir string) {
	t.Helper()
	if refs := run(t, dir, "for-each-ref", "refs/dgett/tmp/"); refs != "" {
		t.Errorf("leftover refs in %s: %s", dir, refs)
	}
}

func TestNoSubmodules(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "r")
	initRepo(t, dir)
	write(t, filepath.Join(dir, "a"), "a\n", 0o644)
	commitAll(t, dir)
	head := run(t, dir, "rev-parse", "HEAD")

	commit, clean := snap(t, dir)
	if !clean || commit != head {
		t.Fatalf("clean repo: got %s %v, want HEAD %s", commit, clean, head)
	}

	write(t, filepath.Join(dir, "a"), "b\n", 0o644)
	commit, clean = snap(t, dir)
	if clean {
		t.Fatal("dirty repo reported clean")
	}
	if p := run(t, dir, "rev-parse", commit+"^"); p != head {
		t.Errorf("parent %s, want %s", p, head)
	}
	if msg := run(t, dir, "log", "-1", "--format=%s", commit); msg != "dgett snapshot" {
		t.Errorf("message %q", msg)
	}
	again, _ := snap(t, dir)
	if again != commit {
		t.Errorf("dirty snapshot not deterministic: %s vs %s", commit, again)
	}
}

func TestSubmoduleClean(t *testing.T) {
	app, lib := newApp(t, t.TempDir())
	commit, clean := snap(t, app)
	if !clean {
		t.Fatal("clean app reported dirty")
	}
	if commit == run(t, app, "rev-parse", "HEAD") {
		t.Fatal("expected an expanded snapshot, got HEAD")
	}
	if msg := run(t, app, "log", "-1", "--format=%s", commit); msg != "dgett snapshot (submodules expanded)" {
		t.Errorf("message %q", msg)
	}
	tree := lsTree(t, app, commit)
	checkLib(t, tree, "lib/")
	if tree["main.txt"] != "100644" {
		t.Error("main.txt missing")
	}
	again, _ := snap(t, app)
	if again != commit {
		t.Errorf("not deterministic: %s vs %s", commit, again)
	}
	noTmpRefs(t, filepath.Join(app, "lib"))
	noTmpRefs(t, lib)

	// export check: push to a bare repo and archive it
	bare := filepath.Join(t.TempDir(), "bare.git")
	run(t, app, "init", "-q", "--bare", bare)
	run(t, app, "push", "-q", bare, commit+":refs/dgett/"+commit)
	out, err := exec.Command("sh", "-c", "git --git-dir="+bare+" archive "+commit+" | tar -t").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"lib/file.txt", "lib/run.sh", "lib/link"} {
		if !strings.Contains(string(out), f+"\n") {
			t.Errorf("archive missing %s:\n%s", f, out)
		}
	}
}

func TestSubmoduleEdited(t *testing.T) {
	app, _ := newApp(t, t.TempDir())
	write(t, filepath.Join(app, "lib", "file.txt"), "edited\n", 0o644)
	commit, clean := snap(t, app)
	if clean {
		t.Fatal("edited submodule reported clean")
	}
	if got := run(t, app, "show", commit+":lib/file.txt"); got != "edited" {
		t.Errorf("lib/file.txt = %q", got)
	}
	noTmpRefs(t, filepath.Join(app, "lib"))
}

func TestSubmoduleMoved(t *testing.T) {
	app, _ := newApp(t, t.TempDir())
	sub := filepath.Join(app, "lib")
	write(t, filepath.Join(sub, "new.txt"), "new\n", 0o644)
	commitAll(t, sub)
	commit, clean := snap(t, app)
	if clean {
		t.Fatal("submodule at another commit reported clean")
	}
	if got := run(t, app, "show", commit+":lib/new.txt"); got != "new" {
		t.Errorf("lib/new.txt = %q", got)
	}
}

func TestNestedSubmodule(t *testing.T) {
	root := t.TempDir()
	inner := filepath.Join(root, "inner")
	initRepo(t, inner)
	write(t, filepath.Join(inner, "deep.txt"), "deep\n", 0o644)
	commitAll(t, inner)

	app, lib := newApp(t, root)
	run(t, lib, "submodule", "add", "-q", inner, "inner")
	commitAll(t, lib)
	sub := filepath.Join(app, "lib")
	run(t, sub, "pull", "-q", "origin", "main")
	run(t, sub, "submodule", "update", "-q", "--init")
	commitAll(t, app)

	commit, clean := snap(t, app)
	if !clean {
		t.Fatal("clean nested app reported dirty")
	}
	tree := lsTree(t, app, commit)
	checkLib(t, tree, "lib/")
	if tree["lib/inner/deep.txt"] != "100644" {
		t.Errorf("nested file missing: %v", tree)
	}
	noTmpRefs(t, filepath.Join(sub, "inner"))
}

func TestSubmoduleNotCheckedOut(t *testing.T) {
	root := t.TempDir()
	app, _ := newApp(t, root)
	clone := filepath.Join(root, "clone")
	run(t, root, "clone", "-q", app, clone)
	head := run(t, clone, "rev-parse", "HEAD")

	r, w, _ := os.Pipe()
	stderr := os.Stderr
	os.Stderr = w
	commit, clean := snap(t, clone)
	os.Stderr = stderr
	w.Close()
	buf := make([]byte, 4096)
	n, _ := r.Read(buf)

	if !strings.Contains(string(buf[:n]), "submodule lib is not checked out") {
		t.Errorf("no warning, stderr: %q", buf[:n])
	}
	if !clean || commit != head {
		t.Errorf("got %s %v, want HEAD %s clean", commit, clean, head)
	}
	if lsTree(t, clone, commit)["lib"] != "160000" {
		t.Error("gitlink not kept")
	}
}
