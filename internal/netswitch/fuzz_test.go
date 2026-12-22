package netswitch

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/quasidock/runwhp/internal/virtio"
)

// FuzzRouter has a guest, and another container's, send any frame.
func FuzzRouter(f *testing.F) {
	self := MAC(selfIP)
	all := [6]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}
	f.Add(ether(all, self, etherARP, arpPacket(1, self, selfIP, [6]byte{}, peerIP)), uint16(0), uint16(0), uint8(3))
	f.Add(ether(MAC(peerIP), self, etherIPv4, ipv4Packet(40)), uint16(34), uint16(16), uint8(1))
	node, mac := solicitedNode(peer6)
	ns := append([]byte{135, 0, 0, 0, 0, 0, 0, 0}, peer6.AsSlice()...)
	ns = append(append(ns, 1, 1), self[:]...)
	f.Add(ether(mac, self, etherIPv6, ipv6Packet(self6, node, 58, ns)), uint16(0), uint16(0), uint8(9))
	f.Add([]byte{}, uint16(1), uint16(1), uint8(0))
	f.Fuzz(func(t *testing.T, frame []byte, start, offset uint16, how uint8) {
		tr := newTestRouter6(t, how&16 != 0)
		end := make(chan struct{})
		defer close(end)
		go func() { // takes what the router delivers
			for {
				select {
				case <-tr.delivered:
				case <-tr.offs:
				case <-end:
					return
				}
			}
		}()
		off := virtio.Offload{NeedsCsum: how&1 != 0, Start: start, Offset: offset}
		if !off.Fits(len(frame)) {
			off = virtio.Offload{} // the device drops such a frame
		}
		switch how >> 1 & 3 {
		case 0:
			tr.FromGuest(frame, off)
		case 1:
			cut := len(frame) * int(how) / 256
			tr.FromGuestParts([][]byte{frame[:cut], frame[cut:]}, off)
		default:
			tr.FromPeer(tr.dir.Peers()[0], bytes.Clone(frame), off)
		}
	})
}

type fuzzLink struct {
	io.Reader
	bytes.Buffer
}

func (l *fuzzLink) Read(p []byte) (int, error) { return l.Reader.Read(p) }
func (l *fuzzLink) Close() error               { return nil }

// FuzzWire reads any bytes as a link's.
func FuzzWire(f *testing.F) {
	hello, _ := json.Marshal(HelloFrom("net", Peer{Container: "c", IP: peerIP, MAC: MAC(peerIP)}, "to"))
	var rec bytes.Buffer
	writeRecord(&rec, ether(MAC(selfIP), MAC(peerIP), etherIPv4, ipv4Packet(60)), virtio.Offload{NeedsCsum: true, Start: 34, Offset: 6})
	f.Add(append(append(hello, '\n'), rec.Bytes()...))
	f.Add(append(append(bytes.Clone(hello), '\n'), 0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0, 0, 0, 0, 0))
	f.Fuzz(func(t *testing.T, in []byte) {
		r := &Router{Self: Peer{IP: selfIP, MAC: MAC(selfIP)}, Gateway: gwIP, GatewayMAC: MAC(gwIP), Local: func([]byte) {},
			Deliver: func(fr []byte, off virtio.Offload) {
				if !off.Fits(len(fr)) {
					t.Errorf("a frame of %d bytes with offload %+v", len(fr), off)
				}
			}, Dir: newFakeDir(peerIP), Links: &fakeLinks{}}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		Serve(ctx, &fuzzLink{Reader: bytes.NewReader(in)}, func(h Hello) (*Router, Peer, error) {
			p, err := PeerFromHello(h)
			return r, p, err
		})
		if ctx.Err() != nil {
			t.Error("still serving a link that ended")
		}
	})
}
