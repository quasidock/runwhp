package vmm

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"time"
)

// slowWriter takes each write after a pause, and keeps their sizes.
type slowWriter struct {
	bytes.Buffer
	sizes []int
}

func (w *slowWriter) Write(p []byte) (int, error) {
	time.Sleep(5 * time.Millisecond)
	w.sizes = append(w.sizes, len(p))
	return w.Buffer.Write(p)
}

// chunkReader gives size bytes at a time, n times.
type chunkReader struct {
	size, n int
	b       byte
}

func (r *chunkReader) Read(p []byte) (int, error) {
	if r.n == 0 {
		return 0, io.EOF
	}
	r.n--
	r.b++
	k := min(r.size, len(p))
	for i := range p[:k] {
		p[i] = r.b
	}
	return k, nil
}

func TestCopyOutput(t *testing.T) {
	var want bytes.Buffer
	for i := 1; i <= 200; i++ {
		want.Write(bytes.Repeat([]byte{byte(i)}, 32<<10))
	}
	w := &slowWriter{}
	n, err := copyOutput(w, &chunkReader{size: 32 << 10, n: 200})
	if err != nil || n != int64(want.Len()) || !bytes.Equal(w.Bytes(), want.Bytes()) {
		t.Fatalf("copied %d of %d, %v, equal %v", n, want.Len(), err, bytes.Equal(w.Bytes(), want.Bytes()))
	}
	// While a write is under way the reads gather: far fewer writes than
	// reads.
	if len(w.sizes) > 50 {
		t.Errorf("%d writes for 200 reads", len(w.sizes))
	}
}

type failWriter struct{ writes int }

func (w *failWriter) Write(p []byte) (int, error) {
	w.writes++
	return 0, errors.New("closed")
}

func TestCopyOutputFails(t *testing.T) {
	r := &chunkReader{size: 1 << 20, n: 20}
	w := &failWriter{}
	if _, err := copyOutput(w, r); err == nil || w.writes != 1 {
		t.Fatalf("%v after %d writes", err, w.writes)
	}
	if r.n != 0 {
		t.Errorf("%d reads left: the rest was not dropped", r.n)
	}
}
