package netstack

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"sync"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

// fuzzStack is one stack for all a process's inputs: making one takes far
// longer than a frame does.
var fuzzStack = sync.OnceValues(func() (*Stack, error) {
	return New(Config{Output: func([]byte) {}, HostGateway: true, Resolver: fakeResolver{},
		Dial: func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no host") },
		Ping: func(context.Context, Echo) (EchoReply, error) { return EchoReply{}, ErrNoReply }})
})

// ipv4Frame is an Ethernet frame from the guest with an IPv4 packet to dst.
func ipv4Frame(dst netip.Addr, proto byte, payload []byte) []byte {
	b := append([]byte{}, GatewayMAC[:]...)
	b = append(append(b, GuestMAC[:]...), 8, 0)
	h := []byte{0x45, 0, 0, 0, 0, 1, 0, 0, 64, proto, 0, 0}
	binary.BigEndian.PutUint16(h[2:], uint16(20+len(payload)))
	h = append(append(h, Guest.AsSlice()...), dst.AsSlice()...)
	sum := uint32(0)
	for i := 0; i < 20; i += 2 {
		sum += uint32(binary.BigEndian.Uint16(h[i:]))
	}
	for sum > 0xffff {
		sum = sum&0xffff + sum>>16
	}
	binary.BigEndian.PutUint16(h[10:], ^uint16(sum))
	return append(append(b, h...), payload...)
}

func udpTo(src, dst uint16, payload []byte) []byte {
	b := binary.BigEndian.AppendUint16(nil, src)
	b = binary.BigEndian.AppendUint16(b, dst)
	b = binary.BigEndian.AppendUint16(b, uint16(8+len(payload)))
	return append(append(b, 0, 0), payload...)
}

// FuzzFrame gives the stack any frame a guest may send: as it is, and as
// the payload of a good packet for the services the stack itself runs.
func FuzzFrame(f *testing.F) {
	q := dnsmessage.Message{Header: dnsmessage.Header{ID: 1, RecursionDesired: true},
		Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName("example.com."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}}}
	dns, _ := q.Pack()
	f.Add(ipv4Frame(DNS, 17, udpTo(1000, 53, dns)), uint8(0))
	f.Add(dns, uint8(1))
	f.Add([]byte{8, 0, 0, 0, 0, 1, 0, 1, 'p', 'i', 'n', 'g'}, uint8(2))
	f.Add([]byte{0x10, 0, 0, 80, 0, 0, 0, 1, 0, 0, 0, 0, 0x50, 2, 0xff, 0xff, 0, 0, 0, 0}, uint8(3))
	f.Add([]byte("payload"), uint8(4))
	f.Add([]byte{}, uint8(0))
	f.Fuzz(func(t *testing.T, in []byte, as uint8) {
		s, err := fuzzStack()
		if err != nil {
			t.Fatal(err)
		}
		if len(in) > 60000 {
			return
		}
		frame := in
		switch as % 5 {
		case 1:
			frame = ipv4Frame(DNS, 17, udpTo(1000, 53, in))
		case 2:
			frame = ipv4Frame(netip.MustParseAddr("192.0.2.9"), 1, in)
		case 3:
			frame = ipv4Frame(Gateway, 6, in)
		case 4:
			frame = ipv4Frame(netip.MustParseAddr("192.0.2.9"), 17, udpTo(1000, 9, in))
		}
		cut := len(frame) * int(as) / 256
		s.InjectParts([][]byte{frame[:cut], nil, frame[cut:]})
	})
}
