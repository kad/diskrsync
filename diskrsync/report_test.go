package main

import (
	"bytes"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dop251/diskrsync"
	"github.com/dop251/spgz"
)

// corruptError returns what reading a cut off compressed image gives.
func corruptError(t *testing.T) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "img")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w, err := spgz.NewFromFile(f, os.O_RDWR|os.O_CREATE)
	if err != nil {
		t.Skip("no compressed files on this filesystem:", err)
	}
	if _, err = w.Write(bytes.Repeat([]byte{'x'}, 100000)); err != nil {
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err == nil {
		err = os.Truncate(path, info.Size()-5)
	}
	if err != nil {
		t.Fatal(err)
	}
	f, err = os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	r, err := spgz.NewFromFile(f, os.O_RDONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	_, err = io.ReadAll(r)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("not the error this test is about: %v", err)
	}
	return err
}

func TestCorruptSourceIsTheCause(t *testing.T) {
	var exit error = &exec.ExitError{}
	corrupt := corruptError(t)
	if got := rootCause(exit, corrupt); got != corrupt {
		t.Error("a corrupt source lost to the exit status of the other side")
	}
}

func TestBothExitStatusesAreNamed(t *testing.T) {
	a, b := &exec.ExitError{}, &exec.ExitError{}
	var src, dst error = a, b
	got := rootCause(src, dst)
	if u, ok := got.(interface{ Unwrap() []error }); !ok || len(u.Unwrap()) != 2 {
		t.Error("only one of two exit statuses is reported")
	}
}

type fakeProc func(errChan chan error)

func (fakeProc) IsLocal() bool { return true }

func (f fakeProc) Start(_ io.Reader, _ io.WriteCloser, errChan chan error, _, _ diskrsync.ProgressListener) error {
	go f(errChan)
	return nil
}

type syncBuffer struct {
	sync.Mutex
	bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.Lock()
	defer b.Unlock()
	return b.Buffer.Write(p)
}

func (b *syncBuffer) String() string {
	b.Lock()
	defer b.Unlock()
	return b.Buffer.String()
}

// The other side may take hours to finish: the cause must be shown when it happens.
func TestFailureIsShownAtOnce(t *testing.T) {
	var out syncBuffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)

	release, done := make(chan struct{}), make(chan error)
	src := fakeProc(func(c chan error) { c <- errors.New("bad sector") })
	dst := fakeProc(func(c chan error) { <-release; c <- nil })
	go func() { done <- transfer(src, dst, &options{}) }()

	for start := time.Now(); !strings.Contains(out.String(), "bad sector"); time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > 2*time.Second {
			t.Error("nothing reported while the other side was still busy")
			break
		}
	}
	close(release)
	if err := <-done; err == nil {
		t.Error("the failure was not returned")
	}
}

// A remote source has nothing to flush, so there is no point waiting for it.
func TestFailedTargetStopsRemoteSource(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\nexec sleep 20\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	opts := &options{noCompress: true}
	done := make(chan error, 1)
	go func() { // a directory cannot be opened as a target
		done <- transfer(createRemoteProc("h", "src", modeSource, opts), createLocalProc(bin, modeTarget, opts), opts)
	}()
	select {
	case err := <-done:
		if err == nil || !strings.HasPrefix(err.Error(), "target error") {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting for the remote source")
	}
}
