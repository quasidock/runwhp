package guestspec

import "fmt"

// The control link, for a guest whose kernel has no virtio sockets, as
// FreeBSD's has none: a network device of init's own, the one with LinkMAC,
// with TCP over IPv4 on it. The host has LinkHost and init LinkGuest, and
// the ports are those of the vsock device. The container never has the
// device: init moves the container's own into its jail's network stack, and
// keeps this one in its own.
//
// In place of the console's ports, init connects to the host's StreamPort,
// once for each of PortControl, PortStdout, PortStderr and PortStdin that
// the container has, each connection starting with a StreamHello line: a
// member's streams, but that init opens them, once its device is up. A
// stream ends with an end of file. The host closes an output's connection
// once it has passed on all of it, and init waits for that before it says
// the container has ended.
//
// StreamShares is one more: the container's host folders, as the messages
// of FUSE, which init passes on between the guest's kernel and the host's
// server in the frames of package fuse. VolumeStream is one for each volume
// that another guest serves, likewise.
const (
	StreamShares = "shares"

	LinkMAC   = "02:52:57:48:50:ff"
	LinkHost  = "169.254.247.1/30"
	LinkGuest = "169.254.247.2/30"
	LinkMTU   = 65500
	// DoorbellPort is the I/O port that has the host look at a slot.
	DoorbellPort = 0x5250
)

// VolumeStream names the stream of the files of the container's i-th volume.
func VolumeStream(i int) string { return fmt.Sprintf("volume%d", i) }
