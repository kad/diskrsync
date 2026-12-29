package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The test binary doubles as diskrsync, so that tests can run it, also as the "remote" side.
func TestMain(m *testing.M) {
	if os.Getenv("DISKRSYNC_AS_MAIN") == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// stand-in for ssh: skip the options and the host, run the rest through a shell like sshd does
const fakeSSH = `#!/bin/sh
while [ "${1#-}" != "$1" ]; do shift; done
shift
exec sh -c "$*"
`

// runCLI runs diskrsync in dir with a stand-in ssh and returns its combined output.
func runCLI(t *testing.T, dir, ssh string, args ...string) (string, error) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return runBinary(t, dir, ssh, self, append([]string{"--no-compress", "--cmd-path", self}, args...)...)
}

// runBinary is runCLI for a given diskrsync executable, without any default arguments.
func runBinary(t *testing.T, dir, ssh, exe string, args ...string) (string, error) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(ssh), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "DISKRSYNC_AS_MAIN=1", "PATH="+bin+":"+os.Getenv("PATH"), "HOME="+dir)
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("timed out; output:\n%s", out)
	}
	return string(out), err
}

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func checkFile(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("%s = %q, want %q", path, got, want)
	}
}

func TestSplit(t *testing.T) {
	for arg, want := range map[string][2]string{
		"file":                       {"", "file"},
		"host:file":                  {"host", "file"},
		"user@host:/a/b":             {"user@host", "/a/b"},
		"host:":                      {"host", "./"},
		"./a:b":                      {"", "./a:b"},
		":a":                         {"", ":a"},
		"/dev/disk/by-path/pci-0:1f": {"", "/dev/disk/by-path/pci-0:1f"},
	} {
		if host, path := split(arg); host != want[0] || path != want[1] {
			t.Errorf("split(%q) = %q, %q; want %q, %q", arg, host, path, want[0], want[1])
		}
	}
}

func TestRemotePaths(t *testing.T) {
	for _, name := range []string{"x y", "a'b", "$(touch pwned)", "semi;touch pwned", "-dash", "*"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, filepath.Join(dir, "src"), "data")
			if out, err := runCLI(t, dir, fakeSSH, "src", "h:"+name); err != nil {
				t.Fatalf("push: %v\n%s", err, out)
			}
			checkFile(t, filepath.Join(dir, name), "data")
			if out, err := runCLI(t, dir, fakeSSH, "h:"+name, "back"); err != nil {
				t.Fatalf("pull: %v\n%s", err, out)
			}
			checkFile(t, filepath.Join(dir, "back"), "data")
			if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
				t.Fatal("path was executed by the remote shell")
			}
		})
	}
}

// An unquoted glob must not overwrite the second source with the first.
func TestExtraArgumentsAreRejected(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a"), "a")
	write(t, filepath.Join(dir, "b"), "b")
	if out, err := runCLI(t, dir, fakeSSH, "a", "b", "c"); err == nil {
		t.Fatalf("accepted three arguments:\n%s", out)
	}
	checkFile(t, filepath.Join(dir, "b"), "b")
}

func TestRemoteHomePath(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "src"), "data")
	if out, err := runCLI(t, dir, fakeSSH, "src", "h:~/home file"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	checkFile(t, filepath.Join(dir, "home file"), "data")
}

// Without --cmd-path the remote runs argv[0], which must survive the remote shell too.
func TestDefaultRemoteCommandWithSpace(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "my tools", "diskrsync")
	write(t, filepath.Join(dir, "src"), "data")
	if err := os.Mkdir(filepath.Dir(exe), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, exe); err != nil {
		t.Fatal(err)
	}
	if out, err := runBinary(t, dir, fakeSSH, exe, "--no-compress", "src", "h:dst"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	checkFile(t, filepath.Join(dir, "dst"), "data")
}

func TestRemoteSourceIntoDirectory(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "small"), "data")
	write(t, filepath.Join(dir, "out", "keep"), "")
	if out, err := runCLI(t, dir, fakeSSH, "h:small", "out/"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	checkFile(t, filepath.Join(dir, "out", "small"), "data")
}

func TestSSHArguments(t *testing.T) {
	t.Run("repeated spaces in flags", func(t *testing.T) {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "src"), "data")
		// fails on an empty argument, as ssh would take it for the host
		ssh := strings.Replace(fakeSSH, "\n", "\nfor a; do [ -n \"$a\" ] || exit 3; done\n", 1)
		if out, err := runCLI(t, dir, ssh, "--ssh-flags=-a  -b", "src", "h:dst"); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	})
	t.Run("host starting with a dash", func(t *testing.T) {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "src"), "data")
		out, err := runCLI(t, dir, fakeSSH, "--", "src", "-oProxyCommand=x:dst")
		if err == nil || !strings.Contains(out, "invalid host") {
			t.Fatalf("err = %v, want invalid host\n%s", err, out)
		}
	})
}

func TestVerboseEmptySource(t *testing.T) {
	for _, dst := range []string{"dst", "h:dst"} {
		t.Run(dst, func(t *testing.T) {
			dir := t.TempDir()
			write(t, filepath.Join(dir, "src"), "")
			if out, err := runCLI(t, dir, fakeSSH, "--verbose", "src", dst); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
		})
	}
}

func TestVerboseKeepsLateRemoteErrors(t *testing.T) {
	// the message arrives after the "ssh" process has exited
	const ssh = "#!/bin/sh\n(exec >/dev/null </dev/null; sleep 0.3; echo boom-from-remote >&2) &\nexit 1\n"
	dir := t.TempDir()
	write(t, filepath.Join(dir, "src"), "data")
	out, err := runCLI(t, dir, ssh, "--verbose", "src", "h:dst")
	if err == nil || !strings.Contains(out, "boom-from-remote") {
		t.Fatalf("err = %v, output lacks the remote error:\n%s", err, out)
	}
}

// A helper of ssh, such as a ProxyCommand, may keep its stderr open after ssh has exited.
func TestVerboseStderrHeldOpen(t *testing.T) {
	ssh := strings.Replace(fakeSSH, "\n", "\n(exec >/dev/null </dev/null; sleep 25) &\n", 1)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "src"), "data")
	if out, err := runCLI(t, dir, ssh, "--verbose", "src", "h:dst"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	checkFile(t, filepath.Join(dir, "dst"), "data")
}

func TestVersion(t *testing.T) {
	out, err := runCLI(t, t.TempDir(), fakeSSH, "--version")
	if err != nil || !strings.HasPrefix(out, "diskrsync ") {
		t.Fatalf("err = %v, output %q", err, out)
	}
}
