package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Ordinary names go to the remote as they are: cmd.exe would keep quotes as part of the name.
func TestPlainPathsAreNotQuoted(t *testing.T) {
	for _, p := range []string{"disk.img", "/dev/vg0/lv_1", "dir/a:b-c"} {
		if got := quotePath(p); got != p {
			t.Errorf("quotePath(%q) = %q", p, got)
		}
	}
}

// sudoers and forced-command rules match the exact remote command.
func TestRemoteCommandHasNoSeparator(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "src"), "data")
	ssh := strings.Replace(fakeSSH, "exec sh", "echo \"$*\" > args\nexec sh", 1)
	if out, err := runCLI(t, dir, ssh, "src", "h:dst"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	args, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(args), " -- ") {
		t.Errorf("remote command: %s", args)
	}
}

// ":name" is most likely "$HOST:name" with HOST empty.
func TestEmptyHostIsRejected(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "src"), "data")
	for _, args := range [][]string{{"src", ":out"}, {":src", "out"}} {
		out, err := runCLI(t, dir, fakeSSH, args...)
		if err == nil || !strings.Contains(out, "empty host") {
			t.Errorf("%v: err = %v, output %q", args, err, out)
		}
	}
}
