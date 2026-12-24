package guestspec

import "fmt"

// A FreeBSD guest, for an image of freebsd/amd64, boots from a disk of its
// own, an ISO 9660 image with the serial BootSerial, whose files are init
// and the Spec, as SpecFile. Its other devices are the container's network
// device, if it has one; the control link's, with LinkMAC, in place of the
// console and the vsock device; the container's root, a disk with the serial
// RootSerial that holds all of the image's layers in one UFS file system;
// the image's own, read-only, with BaseSerial, for diff and commit; one with
// ExtraSerial for each other image whose files a MountLayers mount shows,
// which Mount.Layers names by its number;
// a disk per volume, with VolumeSerial's; and, when FreeBSD.Format or Check
// names a disk, FreeBSD's rescue program, on an ISO 9660 disk with the
// serial RescueSerial.
//
// The kernel has no overlay to stack layers with, so an image's root is
// made once, by a guest booted with Serve set to ServeBase, and each
// container writes to a layer the host keeps over it.
const (
	BootSerial   = "boot"
	RootSerial   = "root"
	BaseSerial   = "base"
	RescueSerial = "rescue"
	// SpecFile is the Spec's name on the boot disk, and RescueFile the
	// program's on the rescue disk.
	SpecFile   = "spec.json"
	RescueFile = "rescue"
	// FuseModule and NullModule are modules of the kernel on the boot disk
	// of a container with host folders, which init has it load.
	FuseModule = "fusefs.ko"
	NullModule = "nullfs.ko"
)

// ExtraSerial is the serial of the root of the i-th other image.
func ExtraSerial(i int) string { return fmt.Sprintf("extra%d", i) }

// FreeBSDRlimit is FreeBSD's number for the resource limit Linux gives the
// number typ, and whether it has one.
func FreeBSDRlimit(typ int) (int, bool) {
	switch typ {
	case 0, 1, 2, 3, 4, 5: // CPU, FSIZE, DATA, STACK, CORE and RSS
		return typ, true
	case 6: // NPROC
		return 7, true
	case 7: // NOFILE
		return 8, true
	case 8: // MEMLOCK
		return 6, true
	case 9: // AS
		return 10, true
	}
	return 0, false
}

// ServeBase is Spec.Serve for a FreeBSD guest that makes an image's root:
// init unpacks the Layers' tars, each a disk with the serial LayerSerial(i),
// bottom first, onto the disk RootSerial, sends Exited and ends.
const ServeBase = "base"

// FreeBSD is what only a FreeBSD guest's Spec says: what init does with the
// rescue program before it mounts anything.
type FreeBSD struct {
	// Format are the serials of disks to make a file system on, and Check
	// those of disks whose file system was not unmounted, to check first.
	// Trim are those of disks whose file system is to tell the disk what it
	// frees from now on, as new ones do.
	Format []string `json:"format,omitempty"`
	Check  []string `json:"check,omitempty"`
	Trim   []string `json:"trim,omitempty"`
	// Now is the host's time as the guest boots, in nanoseconds since the
	// epoch: the kernel knows no clock but what it is told, and a container
	// without Spec.ClockSync is told once.
	Now int64 `json:"now,omitempty"`
	// Slots, if set, are the slots of package fuse, in which the host answers
	// the requests of the container's host folders and of its volumes that
	// others serve, Spec.SharedVolumes.
	Slots *Slots `json:"slots,omitempty"`
	// Extra is how many other images' roots there are.
	Extra int `json:"extra,omitempty"`
}

// Slots says where the slots' memory is, at a guest physical address, out of
// the memory the kernel was told of, and whose each slot is: the name of a
// session's stream, StreamShares or VolumeStream's.
type Slots struct {
	At uint64   `json:"at"`
	Of []string `json:"of"`
}
