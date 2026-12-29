package diskrsync

import (
	"bytes"
	"errors"
	"io"
	"math/rand"
	"os"
	"testing"

	"github.com/dop251/spgz"
)

// failOnce fails a single write, as a disk that was briefly full does.
type failOnce struct {
	memSparseFile
	armed bool
	skip  int
}

func (f *failOnce) WriteAt(p []byte, off int64) (int, error) {
	if f.armed {
		if f.skip == 0 {
			f.armed = false
			return 0, errors.New("no space left")
		}
		f.skip--
	}
	return f.memSparseFile.WriteAt(p, off)
}

func TestFailedWriteIsReported(t *testing.T) {
	const size = 2 << 20 // ends exactly on a write buffer boundary
	srcReader, dstWriter := io.Pipe()
	dstReader, srcWriter := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = Source(bytes.NewReader(bytes.Repeat([]byte{'x'}, size)), size, srcReader, srcWriter, false, false, nil, nil)
		_ = srcWriter.Close()
		_ = srcReader.Close()
	}()
	dst := &failOnce{memSparseFile: memSparseFile{data: make([]byte, size)}, armed: true}
	err := Target(dst, size, dstReader, dstWriter, false, false, nil, nil)
	_ = dstWriter.Close()
	_ = dstReader.Close()
	<-done
	if err == nil {
		t.Fatal("a write failed, but Target reported success")
	}
}

// A retry after a failed write must not leave holes where blocks were already stored.
func TestCompressedWriteRetryKeepsData(t *testing.T) {
	f := &failOnce{}
	sf, err := spgz.NewFromSparseFileSize(f, os.O_RDWR|os.O_CREATE, 3*4096)
	if err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 4*sf.BlockSize())
	rand.New(rand.NewSource(1)).Read(data)
	if _, err = sf.WriteAt(data, 0); err != nil {
		t.Fatal(err)
	}
	f.armed, f.skip = true, 2 // fail after two blocks are stored
	if err = sf.Sync(); err == nil {
		t.Fatal("the write did not fail")
	}
	if err = sf.Sync(); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(data))
	if _, err = sf.ReadAt(got, 0); err != nil {
		t.Fatal(err)
	}
	for i := range data {
		if got[i] != data[i] {
			t.Fatalf("data differs from byte %d", i)
		}
	}
}
