package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/dop251/diskrsync"
)

// shortSource announces 8192 bytes but cannot read any of them.
type shortSource struct{}

func (shortSource) IsLocal() bool { return true }

func (shortSource) Start(r io.Reader, w io.WriteCloser, errChan chan error, _, _ diskrsync.ProgressListener) error {
	go func() {
		err := diskrsync.Source(bytes.NewReader(nil), 8192, r, w, false, false, nil, nil)
		_ = w.Close()
		errChan <- err
	}()
	return nil
}

// The remote source keeps sending after the local target has failed: ssh must be stopped, and
// the local error reported rather than the way ssh ended.
func TestFailedPullStopsSSH(t *testing.T) {
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("needs /dev/full")
	}
	bin := t.TempDir()
	// a header announcing 1<<56 bytes, then an endless stream
	ssh := "#!/bin/sh\nprintf 'BSNC0002\\0\\0\\0\\0\\0\\0\\0\\001\\001'\nexec cat /dev/zero\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(ssh), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	opts := &options{noCompress: true}
	done := make(chan error, 1)
	go func() {
		done <- transfer(createRemoteProc("h", "src", modeSource, opts), createLocalProc("/dev/full", modeTarget, opts), opts)
	}()
	select {
	case err := <-done:
		if !errors.Is(err, syscall.ENOSPC) {
			t.Fatalf("err = %v, want no space left", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("transfer hung")
	}
}

func TestFailingSourceIsReported(t *testing.T) {
	for name, existing := range map[string]string{"new target": "", "existing target": "keep"} {
		t.Run(name, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "dst")
			if err := os.WriteFile(dst, []byte(existing), 0o600); err != nil {
				t.Fatal(err)
			}
			opts := &options{noCompress: true}
			done := make(chan error, 1)
			go func() { done <- transfer(shortSource{}, createLocalProc(dst, modeTarget, opts), opts) }()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("source failed, but transfer reported success")
				}
				t.Log(err)
			case <-time.After(5 * time.Second):
				t.Fatal("transfer hung")
			}
		})
	}
}

func TestRootCause(t *testing.T) {
	real1, real2 := errors.New("real 1"), errors.New("real 2")
	var exit error = &exec.ExitError{}
	for _, c := range []struct{ first, next, want error }{
		{nil, io.EOF, io.EOF},
		{io.EOF, real1, real1},
		{io.ErrClosedPipe, real1, real1},
		{real1, io.EOF, real1},
		{real1, real2, real1},
		{exit, real1, real1},
		{real1, exit, real1},
		{io.EOF, exit, exit},
		{exit, io.EOF, exit},
	} {
		if got := rootCause(c.first, c.next); got != c.want {
			t.Errorf("rootCause(%v, %v) = %v, want %v", c.first, c.next, got, c.want)
		}
	}
}
