package winpipe

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// sddl lets in the user running the test.
func sddl(t *testing.T) string {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	return "D:P(A;;GA;;;SY)(A;;GA;;;" + u.User.Sid.String() + ")"
}

func pipeName(t *testing.T) string {
	return fmt.Sprintf(`\\.\pipe\runwhp-winpipe-test-%d-%s`, os.Getpid(), t.Name())
}

// pair returns a connected client and server.
func pair(t *testing.T) (*Conn, net.Conn) {
	t.Helper()
	l, err := Listen(pipeName(t), sddl(t), 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			t.Error(err)
		}
		accepted <- c
	}()
	c, err := Dial(context.Background(), pipeName(t))
	if err != nil {
		t.Fatal(err)
	}
	s := <-accepted
	t.Cleanup(func() { c.Close(); s.Close() })
	return c, s
}

func TestOrderAndLargeWrites(t *testing.T) {
	c, s := pair(t)
	want := make([]byte, 4<<20)
	for i := range want {
		want[i] = byte(i * 7)
	}
	done := make(chan error, 2)
	// Both ways at once: a read and a write wait together on one handle.
	go func() {
		for off := 0; off < len(want); off += 1 << 20 {
			if _, err := c.Write(want[off : off+1<<20]); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	go func() {
		_, err := s.Write(want)
		done <- err
	}()
	got := make([]byte, len(want))
	if _, err := io.ReadFull(s, got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("server read other bytes than the client wrote")
	}
	if _, err := io.ReadFull(c, got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("client read other bytes than the server wrote")
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestCloseWakesRead(t *testing.T) {
	c, _ := pair(t)
	errc := make(chan error, 1)
	go func() {
		_, err := c.Read(make([]byte, 16))
		errc <- err
	}()
	time.Sleep(50 * time.Millisecond)
	c.Close()
	select {
	case err := <-errc:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("read after close: %v, want net.ErrClosed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a pending read did not return after Close")
	}
}

func TestEOF(t *testing.T) {
	c, s := pair(t)
	s.Close()
	if _, err := c.Read(make([]byte, 16)); err != io.EOF {
		t.Fatalf("read after the server closed: %v, want EOF", err)
	}
}

func TestDeadline(t *testing.T) {
	_, s := pair(t)
	s.SetDeadline(time.Now().Add(50 * time.Millisecond))
	start := time.Now()
	_, err := s.Read(make([]byte, 16))
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("read past the deadline: %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("read returned after %v", d)
	}
	s.SetDeadline(time.Time{})
}

func TestWinioClient(t *testing.T) {
	l, err := Listen(pipeName(t), sddl(t), 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		io.Copy(c, c)
		c.Close()
	}()
	c, err := winio.DialPipeContext(context.Background(), pipeName(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write([]byte("hello"))
	b := make([]byte, 5)
	if _, err := io.ReadFull(c, b); err != nil || string(b) != "hello" {
		t.Fatalf("echo: %q %v", b, err)
	}
}

func TestNoServer(t *testing.T) {
	_, err := Dial(context.Background(), pipeName(t))
	if !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		t.Fatalf("dial with no server: %v", err)
	}
}

func TestListenTwice(t *testing.T) {
	l, err := Listen(pipeName(t), sddl(t), 4096)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if l2, err := Listen(pipeName(t), sddl(t), 4096); err == nil {
		l2.Close()
		t.Fatal("a second listener on the same pipe")
	}
}
