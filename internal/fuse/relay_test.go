package fuse

import (
	"net"
	"testing"
	"time"
)

// relayPair is a FreeBSD guest's stream, r at its other end, whose server
// serves fs as it would a Linux guest.
func relayPair(t *testing.T, fs FileSystem) (guest net.Conn, r *Relay) {
	t.Helper()
	near, far := net.Pipe()
	served := make(chan struct{})
	go func() {
		defer close(served)
		ServeStream(far, &Server{FS: fs}, nil)
	}()
	f := NewForwarder(near)
	guest, host := net.Pipe()
	r = NewRelay(host, f)
	r.Wait = time.Second
	ended := make(chan error, 1)
	go func() { ended <- r.Run() }()
	t.Cleanup(func() {
		guest.Close()
		if err := <-ended; err != nil {
			t.Errorf("the relay ended with %v", err)
		}
		f.Close()
		<-served
	})
	guest.SetDeadline(time.Now().Add(20 * time.Second))
	return guest, r
}

// What FreeBSD's kernel asks for reaches a server for Linux in Linux's
// words, whichever way it comes, and the guest is told to cache nothing.
func TestRelay(t *testing.T) {
	const bsdCreat = 0x200 // Linux's O_TRUNC
	opened := make(chan uint32, 1)
	fs := &fakeFS{
		open:   func(flags uint32) (uint64, error) { opened <- flags; return 7, nil },
		create: func(_ string, flags uint32) (Entry, uint64, error) { opened <- flags; return Entry{Node: 3}, 8, nil },
	}
	guest, r := relayPair(t, fs)
	slot := make([]byte, MaxFrame)
	ways := map[string]func([]byte) []byte{
		"in a slot": func(req []byte) []byte {
			n, now := r.ServeSlot(req, slot)
			if !now {
				t.Error("an answer that came at once was late")
			}
			return slot[:n]
		},
		"on the stream": func(req []byte) []byte {
			if _, err := guest.Write(frame(req, MaxFrame)); err != nil {
				t.Fatal(err)
			}
			var buf []byte
			b, _, err := readFrame(guest, &buf)
			if err != nil {
				t.Fatal(err)
			}
			return b
		},
	}
	for way, ask := range ways {
		for _, c := range []struct {
			op, flags, want uint32
			at              int // the reply's flags
		}{
			{opOpen, ORdonly, ORdonly, outHeaderLen + 8}, {opOpen, OWronly, ORdwr, outHeaderLen + 8}, {opOpen, ORdwr | bsdCreat, ORdwr, outHeaderLen + 8},
			{opCreate, bsdCreat | OWronly, OCreat | ORdwr, outHeaderLen + 136}, {opCreate, bsdCreat | ORdwr, OCreat | ORdwr, outHeaderLen + 136},
		} {
			reply := ask(request(c.op, 2, c.flags, uint32(0o644), uint64(0), "name"))
			if le.Uint32(reply[4:]) != 0 || le.Uint64(reply[8:]) != 42 {
				t.Fatalf("%s, %s: answered % x", way, opName(c.op), reply[:outHeaderLen])
			}
			if got := <-opened; got != c.want {
				t.Errorf("%s, %s with %#x: the server opens with %#x, want %#x", way, opName(c.op), c.flags, got, c.want)
			}
			if f := le.Uint32(reply[c.at:]); f != fopenDirectIO {
				t.Errorf("%s, %s: the guest is to use its cache: %#x", way, opName(c.op), f)
			}
		}
		// An error is passed on whole.
		if b := ask(request(opMkdir, 1, uint32(0), uint32(0), "x")); len(b) != outHeaderLen || int32(le.Uint32(b[4:])) != -int32(ENOSYS) {
			t.Errorf("%s: an error came as % x", way, b)
		}
	}
	if n, now := r.ServeSlot(request(opForget, 1, uint64(1)), slot); n != 0 || !now {
		t.Errorf("a request without an answer: %d, %v", n, now)
	}
}

// typedLocks notes the types of the locks it is asked for.
type typedLocks struct {
	*lockFS
	asked []uint32
}

func (f *typedLocks) Setlk(_ Context, _, _, _ uint64, lk Lock, _ uint32, _ bool) error {
	f.asked = append(f.asked, lk.Type)
	return nil
}

func (f *typedLocks) Getlk(_ Context, _, _, _ uint64, lk Lock, _ uint32) (Lock, error) {
	f.asked = append(f.asked, lk.Type)
	return lk, nil
}

// FreeBSD's locks are Linux's of the same meaning, though not of the same
// number, both ways.
func TestRelayLocks(t *testing.T) {
	fs := &typedLocks{lockFS: newLockFS()}
	_, r := relayPair(t, fs)
	slot := make([]byte, MaxFrame)
	for _, c := range []struct{ bsd, linux uint32 }{{FreeBSDLockRead, LockRead}, {FreeBSDLockWrite, LockWrite}, {FreeBSDLockUnlock, LockUnlock}} {
		for _, op := range []uint32{opSetlk, opGetlk} {
			n, now := r.ServeSlot(request(op, 2, uint64(7), uint64(1), uint64(0), uint64(LockToEnd), c.bsd, uint32(1), uint64(0)), slot)
			if !now || le.Uint32(slot[4:]) != 0 {
				t.Fatalf("%s of type %d: % x, %v", opName(op), c.bsd, slot[:n], now)
			}
			if got := fs.asked[len(fs.asked)-1]; got != c.linux {
				t.Errorf("%s of type %d is type %d to the server, want %d", opName(op), c.bsd, got, c.linux)
			}
			if op == opGetlk && le.Uint32(slot[outHeaderLen+16:]) != c.bsd {
				t.Errorf("a lock of type %d is said to be type %d", c.bsd, le.Uint32(slot[outHeaderLen+16:]))
			}
		}
	}
}

// An answer that is long in coming comes on the stream, and holds up neither
// the processor that asked nor other requests.
func TestRelayLate(t *testing.T) {
	let := make(chan struct{})
	fs := newLockFS()
	fs.open = func(uint32) (uint64, error) { <-let; return 7, nil }
	fs.lookup = func(uint64, string) (Entry, error) { return Entry{Node: 5}, nil }
	fs.holder[2] = 99 // so that a lock waits
	guest, r := relayPair(t, fs)
	r.Wait = 20 * time.Millisecond
	slot := make([]byte, MaxFrame)
	// An open that changes nothing is served as it is read, and holds up
	// what comes after it; this one is not.
	create := request(opOpen, 2, uint32(0), uint32(0))
	start := time.Now()
	if _, now := r.ServeSlot(create, slot); now {
		t.Fatal("an answer came before it was given")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the processor waited %v", d)
	}
	close(let)
	var buf []byte
	b, _, err := readFrame(guest, &buf)
	if err != nil || le.Uint64(b[8:]) != 42 || le.Uint64(b[outHeaderLen:]) != 7 {
		t.Fatalf("on the stream: % x, %v", b, err)
	}

	lock := request(OpSetlkw, 2, uint64(7), uint64(1), uint64(0), uint64(LockToEnd), uint32(FreeBSDLockWrite), uint32(1), uint64(0))
	le.PutUint64(lock[8:], 43)
	if _, now := r.ServeSlot(lock, slot); now {
		t.Error("a lock another holds was given at once")
	}
	if n, now := r.ServeSlot(request(opLookup, 1, "x"), slot); !now || le.Uint64(slot[outHeaderLen:n]) != 5 {
		t.Errorf("a request beside a lock that waits: %v", now)
	}
	fs.mu.Lock()
	delete(fs.holder, 2)
	fs.cond.Broadcast()
	fs.mu.Unlock()
	if b, _, err = readFrame(guest, &buf); err != nil || le.Uint64(b[8:]) != 43 || le.Uint32(b[4:]) != 0 {
		t.Errorf("the lock, on the stream: % x, %v", b, err)
	}
}
