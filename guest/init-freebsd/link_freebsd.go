package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"time"

	"golang.org/x/sys/unix"

	"github.com/quasidock/runwhp/internal/guestspec"
)

// openStream connects to the host for the stream name, as StreamHello says.
func openStream(name string) (*os.File, error) {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	host := netip.MustParsePrefix(guestspec.LinkHost).Addr().As4()
	err = unix.Connect(fd, &unix.SockaddrInet4{Addr: host, Port: guestspec.StreamPort})
	if errors.Is(err, unix.EINTR) {
		// A signal ended the wait, as the runtime sends them, and the
		// connection is still being made: it is there once the socket can
		// be written to.
		err = connected(fd)
	}
	if err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("connecting to the host for %s: %w", name, err)
	}
	f, err := connFile(fd, name)
	if err != nil {
		return nil, err
	}
	hello, _ := json.Marshal(guestspec.StreamHello{Stream: name})
	if _, err := f.Write(append(hello, '\n')); err != nil {
		f.Close()
		return nil, fmt.Errorf("opening %s: %w", name, err)
	}
	return f, nil
}

// connected waits until the connection fd is making is made.
func connected(fd int) error {
	for {
		_, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLOUT}}, -1)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		e, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_ERROR)
		if err == nil && e != 0 {
			err = unix.Errno(e)
		}
		return err
	}
}

// connFile is a connection as a file whose reads and writes wait in the
// runtime, not in a thread each.
func connFile(fd int, name string) (*os.File, error) {
	unix.SetsockoptInt(fd, unix.IPPROTO_TCP, unix.TCP_NODELAY, 1)
	if err := unix.SetNonblock(fd, true); err != nil {
		unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

// listen listens on a port of the control link, which only the host
// reaches: the container has a network stack of its own.
func listen(port int) (accept func() (*os.File, error), err error) {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	if err = unix.Bind(fd, &unix.SockaddrInet4{Addr: netip.MustParsePrefix(guestspec.LinkGuest).Addr().As4(), Port: port}); err == nil {
		err = unix.Listen(fd, 64)
	}
	if err != nil {
		unix.Close(fd)
		return nil, err
	}
	return func() (*os.File, error) {
		for {
			nfd, _, err := unix.Accept4(fd, unix.SOCK_CLOEXEC)
			if errors.Is(err, unix.EINTR) || errors.Is(err, unix.ECONNABORTED) {
				continue
			}
			if err != nil {
				return nil, err
			}
			return connFile(nfd, "exec")
		}
	}, nil
}

// finish ends an output's stream and waits, for as long as it takes, until
// the host has passed all of it on, which it says by closing its end.
func finish(f *os.File) {
	rc, err := f.SyscallConn()
	if err != nil {
		return
	}
	rc.Control(func(fd uintptr) { unix.Shutdown(int(fd), unix.SHUT_WR) })
	b := make([]byte, 1)
	for {
		if _, err := f.Read(b); err != nil {
			f.Close()
			return
		}
	}
}

// closeSent ends a connection and closes it once the host has all that was
// written to it, and knows of its end: a machine that stops sends nothing
// more.
func closeSent(f *os.File) {
	defer f.Close()
	rc, err := f.SyscallConn()
	if err != nil {
		return
	}
	ended := false
	rc.Control(func(fd uintptr) { ended = unix.Shutdown(int(fd), unix.SHUT_WR) != nil })
	for deadline := time.Now().Add(5 * time.Second); !ended && time.Now().Before(deadline); {
		rc.Control(func(fd uintptr) { ended = endAcknowledged(int(fd)) })
		if !ended {
			time.Sleep(200 * time.Microsecond)
		}
	}
}
