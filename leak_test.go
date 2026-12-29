package diskrsync

import (
	"bytes"
	"fmt"
	"io"
	"runtime"
	"testing"
	"time"
)

func TestTargetWithoutPeerDoesNotLeak(t *testing.T) {
	before := runtime.NumGoroutine()
	for range 50 {
		_ = Target(&memSparseFile{}, 0, bytes.NewReader(nil), io.Discard, false, false, nil, nil)
	}
	time.Sleep(100 * time.Millisecond)
	if n := runtime.NumGoroutine() - before; n > 5 {
		t.Fatalf("%d goroutines left behind", n)
	}
}

func TestShortReadKeepsOtherErrors(t *testing.T) {
	err := fmt.Errorf("corrupt block: %w", io.ErrUnexpectedEOF)
	if got := shortRead(err); got != err {
		t.Fatalf("reworded as %q", got)
	}
}
