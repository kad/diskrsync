package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dop251/diskrsync"
	"github.com/dop251/spgz"
)

func TestTooSmallDeviceIsLeftAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "device")
	write(t, path, "0123456789")
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	dev := deviceFile{spgz.NewSparseFileWithoutHolePunching(f)}
	defer func() { _ = dev.Close() }()

	srcReader, dstWriter := io.Pipe()
	dstReader, srcWriter := io.Pipe()
	go func() {
		_ = diskrsync.Source(bytes.NewReader(bytes.Repeat([]byte{'x'}, 20)), 20, srcReader, srcWriter, false, false, nil, nil)
		_ = srcWriter.Close()
	}()
	err = diskrsync.Target(dev, 10, dstReader, dstWriter, false, false, nil, nil)
	_ = dstReader.Close()
	_ = dstWriter.Close()
	if err == nil || !strings.Contains(err.Error(), "too small") {
		t.Errorf("err = %v, want device too small", err)
	}
	checkFile(t, path, "0123456789")
}

func TestNoNewFilesUnderDev(t *testing.T) {
	for path, want := range map[string]bool{
		"/dev/vg0/lv_typo": false,
		"/tmp/../dev/sdz":  false,
		"/dev/shm/img":     true,
		"/srv/dev/img":     true,
		"img":              true,
	} {
		if got := mayCreate(path); got != want {
			t.Errorf("mayCreate(%q) = %v", path, got)
		}
	}
}

func TestVerboseUnwritableStderr(t *testing.T) {
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skip("needs /dev/full")
	}
	defer func() { _ = full.Close() }()

	// a few separate messages on stderr before and after the sync
	ssh := strings.Replace(fakeSSH, "exec sh -c \"$*\"", "echo a >&2; sleep 0.1; echo b >&2\nsh -c \"$*\"\nrc=$?; sleep 0.1; echo c >&2; sleep 0.1; echo d >&2; exit $rc", 1)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "ssh"), ssh)
	if err := os.Chmod(filepath.Join(dir, "ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "src"), "data")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "--verbose", "--no-compress", "--cmd-path", self, "src", "h:dst")
	cmd.Dir, cmd.Stderr = dir, full
	cmd.Env = append(os.Environ(), "DISKRSYNC_AS_MAIN=1", "PATH="+dir+":"+os.Getenv("PATH"))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("hung")
	}
}

type blockingListener struct{}

func (blockingListener) Start(int64)  { bufStderr.Block() } // as a progress bar does
func (blockingListener) Update(int64) {}

// Messages following the progress output must not be written over the bars.
func TestRemoteErrorsWaitForTheBars(t *testing.T) {
	bin := t.TempDir()
	ssh := "#!/bin/sh\nprintf '[Start sync]\\nSize: 10\\nUpdate: 10\\nboom\\n' >&2\n"
	write(t, filepath.Join(bin, "ssh"), ssh)
	if err := os.Chmod(filepath.Join(bin, "ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	var shown syncBuffer
	bufStderr.w = &shown
	defer func() { bufStderr.Release(); bufStderr.w = os.Stderr }()

	// the calc phase is skipped, as for an empty common part
	p := createRemoteProc("h", "dst", modeTarget, &options{})
	errChan := make(chan error, 1)
	if err := p.Start(strings.NewReader(""), discardCloser{io.Discard}, errChan, blockingListener{}, blockingListener{}); err != nil {
		t.Fatal(err)
	}
	if err := <-errChan; err != nil {
		t.Fatal(err)
	}
	if got := shown.String(); got != "" {
		t.Fatalf("written while the bars are active: %q", got)
	}
	bufStderr.Release()
	if got := shown.String(); got != "boom\n" {
		t.Fatalf("after the bars: %q", got)
	}
}

type discardCloser struct{ io.Writer }

func (discardCloser) Close() error { return nil }
