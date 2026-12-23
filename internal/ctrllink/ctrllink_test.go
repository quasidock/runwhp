package ctrllink

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/guestspec"
	"github.com/quasidock/runwhp/internal/virtio"
)

// pair is a link's two ends, back to back.
func pair(t testing.TB) (host, guest *Link) {
	t.Helper()
	host, guest = &Link{}, &Link{}
	to := func(l *Link) func([]byte) {
		return func(frame []byte) {
			l.inject([][]byte{frame[:min(len(frame), 14)], frame[min(len(frame), 14):]})
			virtio.PutFrame(frame)
		}
	}
	// Each has to be there before the other sends: neither does unasked.
	if err := guest.start(guestspec.LinkGuest, guestspec.LinkHost, "\x02\x52\x57\x48\x50\xff", nil, to(host)); err != nil {
		t.Fatal(err)
	}
	if err := host.start(guestspec.LinkHost, guestspec.LinkGuest, hostMAC, nil, to(guest)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { host.Close(); guest.Close() })
	return host, guest
}

// dialled is a connection guest made to a port of host's.
func dialled(t testing.TB, host, guest *Link, port uint32) (h, g Conn) {
	t.Helper()
	ln, err := host.Listen(port)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if g, err = guest.Dial(ctx, port); err != nil {
		t.Fatal(err)
	}
	if h, err = ln.Accept(); err != nil {
		t.Fatal(err)
	}
	return h, g
}

// TestHalfClose has each way of a connection carry bytes, whole and in
// order, and end by itself.
func TestHalfClose(t *testing.T) {
	host, guest := pair(t)
	h, g := dialled(t, host, guest, guestspec.StreamPort)
	defer h.Close()
	defer g.Close()
	data := make([]byte, 20<<20)
	rng := rand.NewChaCha8([32]byte{60})
	rng.Read(data)
	for _, way := range []struct {
		name     string
		from, to Conn
	}{{"from the guest", g, h}, {"to the guest", h, g}} {
		go func() {
			way.from.Write(data)
			way.from.CloseWrite()
		}()
		way.to.SetReadDeadline(time.Now().Add(30 * time.Second))
		sum := sha256.New()
		n, err := io.Copy(sum, way.to)
		want := sha256.Sum256(data)
		if err != nil || n != int64(len(data)) || !bytes.Equal(sum.Sum(nil), want[:]) {
			t.Fatalf("%s: %d bytes of %d, %v, the right ones: %v", way.name, n, len(data), err, bytes.Equal(sum.Sum(nil), want[:]))
		}
	}
}

// TestWait has what the guest sent last be read after the guest is gone.
func TestWait(t *testing.T) {
	host, guest := pair(t)
	if !host.Wait(0) {
		t.Error("a link with no connections has some")
	}
	h, g := dialled(t, host, guest, guestspec.StreamPort)
	g.Write([]byte("the last words"))
	g.CloseWrite()
	// The host's stack has it all, but nobody has read it yet.
	time.Sleep(100 * time.Millisecond)
	guest.Close()
	if host.Wait(20 * time.Millisecond) {
		t.Error("the link did not wait for a connection in use")
	}
	go func() {
		got, err := io.ReadAll(h)
		if err != nil || string(got) != "the last words" {
			t.Errorf("read %q, %v", got, err)
		}
		h.Close()
		h.Close()
	}()
	if !host.Wait(5 * time.Second) {
		t.Error("the link still waits for a connection that was closed")
	}
}

func TestRefused(t *testing.T) {
	host, guest := pair(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	start := time.Now()
	if _, err := guest.Dial(ctx, 445); err == nil {
		t.Error("the host answered on a port runwhp does not listen on")
	} else if time.Since(start) > 2*time.Second {
		t.Errorf("the host took %v to refuse: %v", time.Since(start), err)
	}
	for _, p := range []uint32{0, 65536} {
		if _, err := host.Dial(ctx, p); err == nil {
			t.Errorf("port %d was dialled", p)
		}
		if _, err := host.Listen(p); err == nil {
			t.Errorf("port %d was listened on", p)
		}
	}
}

// TestClose has the link's end wake whoever waits on it.
func TestClose(t *testing.T) {
	host, guest := pair(t)
	ln, err := host.Listen(9)
	if err != nil {
		t.Fatal(err)
	}
	h, _ := dialled(t, host, guest, guestspec.StreamPort)
	errs := make(chan error, 3)
	go func() { _, err := ln.Accept(); errs <- err }()
	go func() { _, err := h.Read(make([]byte, 1)); errs <- err }()
	silent := &Link{}
	if err := silent.start(guestspec.LinkHost, guestspec.LinkGuest, hostMAC, nil, func([]byte) {}); err != nil {
		t.Fatal(err)
	}
	go func() { _, err := silent.Dial(context.Background(), 1); errs <- err }()
	time.Sleep(50 * time.Millisecond)
	host.Close()
	silent.Close()
	for range 3 {
		select {
		case err := <-errs:
			if err == nil {
				t.Error("nothing was wrong with a closed link")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a closed link left something waiting")
		}
	}
	if _, err := host.Dial(context.Background(), 1); !errors.Is(err, net.ErrClosed) {
		t.Errorf("a closed link was dialled: %v", err)
	}
}

// FuzzCtrlLink sends the host's end any frames, beside a connection that
// has to go on working.
func FuzzCtrlLink(f *testing.F) {
	arp := []byte("\xff\xff\xff\xff\xff\xff\x02\x52\x57\x48\x50\xff\x08\x06\x00\x01\x08\x00\x06\x04\x00\x01\x02\x52\x57\x48\x50\xff\xa9\xfe\xf7\x02\x00\x00\x00\x00\x00\x00\xa9\xfe\xf7\x01")
	syn := []byte("\x02\x52\x57\x48\x50\xfe\x02\x52\x57\x48\x50\xff\x08\x00\x45\x00\x00\x28\x00\x01\x00\x00\x40\x06\x00\x00\xa9\xfe\xf7\x02\xa9\xfe\xf7\x01\x10\x00\x04\x08\x00\x00\x00\x01\x00\x00\x00\x00\x50\x02\xff\xff\x00\x00\x00\x00")
	f.Add(arp)
	f.Add(syn)
	f.Add(append(append([]byte{42}, arp...), syn...))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, in []byte) {
		host, guest := pair(t)
		h, g := dialled(t, host, guest, guestspec.StreamPort)
		// The input is frames, each after a byte that gives its length.
		for len(in) > 1 {
			n := min(int(in[0]), len(in)-1)
			host.inject([][]byte{in[1 : 1+n/2], in[1+n/2 : 1+n]})
			in = in[1+n:]
		}
		go g.Write([]byte("still here"))
		h.SetReadDeadline(time.Now().Add(5 * time.Second))
		got := make([]byte, 10)
		if _, err := io.ReadFull(h, got); err != nil {
			// A frame can end the connection, or give the guest's address
			// away, as only the guest itself could; the link has to live.
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			host.Dial(ctx, 1)
		}
		_ = host.Stats()
	})
}
