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
	"github.com/dop251/spgz"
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

// fullTarget takes 1 MiB and then fails, as a full disk does. It does not claim to be local, so
// that nothing but the broken pipe can stop the source.
type fullTarget struct{}

func (fullTarget) IsLocal() bool { return false }

func (fullTarget) Start(r io.Reader, w io.WriteCloser, errChan chan error, _, _ diskrsync.ProgressListener) error {
	go func() {
		_, _ = io.CopyN(io.Discard, r, 1<<20)
		_ = w.Close()
		errChan <- syscall.ENOSPC
	}()
	return nil
}

// The remote source keeps sending after the local target has failed: ssh must be stopped, and
// the local error reported rather than the way ssh ended.
func TestFailedPullStopsSSH(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\nexec cat /dev/zero\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	done := make(chan error, 1)
	go func() {
		done <- transfer(createRemoteProc("h", "src", modeSource, &options{}), fullTarget{}, &options{})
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

func TestDeviceTruncate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "device")
	write(t, path, "0123456789")
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	dev := deviceFile{spgz.NewSparseFileWithoutHolePunching(f)}
	defer func() { _ = dev.Close() }()

	if err := dev.Truncate(4); err != nil {
		t.Fatalf("a device larger than the source must be accepted: %v", err)
	}
	checkFile(t, path, "0123456789")
	if err := dev.Truncate(11); err == nil {
		t.Fatal("a source larger than the device must be an error")
	}
}
