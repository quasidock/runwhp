package guestspec

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func shortMessages(t testing.TB, n int) {
	maxMessage = n
	t.Cleanup(func() { maxMessage = MaxMessage })
}

func TestReadMessage(t *testing.T) {
	shortMessages(t, 100)
	long := `"` + strings.Repeat("x", 90) + `"`
	r := bufio.NewReaderSize(strings.NewReader("1\n"+long+"\n{\n\"a\"\n\""+strings.Repeat("y", 200)), 16)
	var n int
	if err := ReadMessage(r, &n); err != nil || n != 1 {
		t.Errorf("%d, %v", n, err)
	}
	var s string
	if err := ReadMessage(r, &s); err != nil || len(s) != 90 {
		t.Errorf("a message longer than the reader's buffer: %d bytes, %v", len(s), err)
	}
	if err := ReadMessage(r, &s); err == nil || errors.Is(err, ErrMessageTooLong) {
		t.Errorf("bad JSON: %v", err)
	}
	if err := ReadMessage(r, &s); err != nil || s != "a" {
		t.Errorf("after bad JSON: %q, %v", s, err)
	}
	if err := ReadMessage(r, &s); !errors.Is(err, ErrMessageTooLong) {
		t.Errorf("a message with no end: %v", err)
	}
}

func TestMessageSplitter(t *testing.T) {
	shortMessages(t, 10)
	in := "one\n\ntwo\n" + strings.Repeat("z", 25) + "\n0123456789\n0123456789a\nlast"
	want := []string{"one", "", "two", "0123456789"}
	for n := 1; n <= len(in); n++ {
		var s MessageSplitter
		var got []string
		for p := []byte(in); len(p) > 0; p = p[min(n, len(p)):] {
			s.Write(p[:min(n, len(p))], func(m []byte) { got = append(got, string(m)) })
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("in pieces of %d: %q, want %q", n, got, want)
		}
	}
}

// FuzzMessages reads what a guest may send where the host expects init's
// messages, files and hellos.
func FuzzMessages(f *testing.F) {
	for _, v := range []any{Event{Exited: true, Exit: 1, Error: "x"}, Event{Listen: &ListenChange{Add: []Listener{{Proto: "tcp", Port: 80}}}},
		ExecEvent{ID: "a", Streams: []string{"stdout"}}, SocketHello{Token: "t", Mount: -1}, WatchAck{Seq: 1}, BreakDone{Vol: 1, Ack: []byte("a")}} {
		b, _ := json.Marshal(v)
		f.Add(append(b, '\n'), uint8(3))
	}
	var files bytes.Buffer
	WriteFileHeader(&files, 5)
	files.WriteString("hello")
	WriteFileError(&files, "no such file")
	f.Add(files.Bytes(), uint8(200))
	files.Reset()
	WriteFilesRequest(&files, 1, []string{"/etc/passwd", ""})
	f.Add(files.Bytes(), uint8(1))
	f.Fuzz(func(t *testing.T, in []byte, piece uint8) {
		shortMessages(t, 1000)
		n := int(piece) + 1
		var s MessageSplitter
		var split, read [][]byte
		for p := in; len(p) > 0; p = p[min(n, len(p)):] {
			s.Write(p[:min(n, len(p))], func(m []byte) {
				if len(m) > maxMessage {
					t.Fatalf("a message of %d bytes", len(m))
				}
				split = append(split, bytes.Clone(m))
				var ev Event
				json.Unmarshal(m, &ev)
			})
		}
		whole := in[:bytes.LastIndexByte(in, '\n')+1]
		for _, m := range bytes.Split(whole, []byte("\n")) {
			if len(m) <= maxMessage {
				read = append(read, m)
			}
		}
		read = read[:len(read)-1]
		if len(split) != len(read) {
			t.Fatalf("%d messages, want %d", len(split), len(read))
		}
		for i := range split {
			if !bytes.Equal(split[i], read[i]) {
				t.Fatalf("message %d is %q, want %q", i, split[i], read[i])
			}
		}
		for _, v := range []any{&ExecEvent{}, &SocketHello{}, &WatchAck{}, &BreakDone{}, &ImportReply{}} {
			r := bufio.NewReaderSize(bytes.NewReader(in), 16)
			for range 100 {
				if err := ReadMessage(r, v); err != nil {
					break
				}
			}
		}
		r := bytes.NewReader(in)
		for range 100 {
			if _, err := ReadFileHeader(r); err != nil {
				break
			}
		}
		ReadFilesRequest(bytes.NewReader(in))
	})
}
