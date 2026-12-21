//go:build windows

package vmm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/volume"
)

// ask sends req to r over an in-memory connection and returns its reply,
// and the connection, after it.
func askRelay(t *testing.T, r *volumeRelay, req volume.ServerRequest) (volume.ServerReply, net.Conn) {
	t.Helper()
	client, server := net.Pipe()
	go r.handle(server)
	line, _ := json.Marshal(req)
	go client.Write(append(line, '\n'))
	rep, err := volume.ReadReply(bufio.NewReader(client))
	if err != nil {
		t.Fatalf("%s: %v", req.Op, err)
	}
	return rep, client
}

// A container serving its volume says so in status, and does not stop for
// volume rm.
func TestVolumeRelayHolder(t *testing.T) {
	r := newVolumeRelay(func(context.Context) (io.ReadWriteCloser, error) { return nil, errors.New("no guest") }, t.Logf, false)
	r.holder = "web"
	rep, c := askRelay(t, r, volume.ServerRequest{Op: volume.OpStatus})
	c.Close()
	if !rep.OK || rep.Holder != "web" || rep.Clients != 0 {
		t.Errorf("status: %+v", rep)
	}
	rep, c = askRelay(t, r, volume.ServerRequest{Op: volume.OpStop})
	c.Close()
	if rep.OK || rep.Error == "" {
		t.Errorf("stop of a container's: %+v", rep)
	}
	// A connect the guest cannot take says why.
	rep, c = askRelay(t, r, volume.ServerRequest{Op: volume.OpConnect, Container: "c1"})
	c.Close()
	if rep.OK || rep.Error != "no guest" {
		t.Errorf("connect: %+v", rep)
	}
	// It lets the client go once the reply is sent.
	for deadline := time.Now().Add(5 * time.Second); r.count() != 0 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	if r.count() != 0 {
		t.Errorf("%d clients after a failed connect", r.count())
	}
}

// A volume's own server hands a stop to its loop, and refuses connects
// once stopping.
func TestVolumeRelayServer(t *testing.T) {
	r := newVolumeRelay(func(context.Context) (io.ReadWriteCloser, error) { return nil, errors.New("no guest") }, t.Logf, false)
	r.stops = make(chan net.Conn, 1)
	client, server := net.Pipe()
	go r.handle(server)
	line, _ := json.Marshal(volume.ServerRequest{Op: volume.OpStop})
	go client.Write(append(line, '\n'))
	got := <-r.stops
	got.Close()
	client.Close()
	if !r.beginStop() {
		t.Fatal("a relay serving nobody did not stop")
	}
	rep, c := askRelay(t, r, volume.ServerRequest{Op: volume.OpConnect, Container: "c1"})
	c.Close()
	if !rep.Busy {
		t.Errorf("connect to a server stopping: %+v", rep)
	}
}
