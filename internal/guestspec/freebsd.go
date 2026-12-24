package guestspec

// A FreeBSD guest, for an image of freebsd/amd64, boots from a disk of its
// own, an ISO 9660 image with the serial BootSerial, whose files are init
// and the Spec, as SpecFile. Its other devices are the container's network
// device, if it has one; the control link's, with LinkMAC, in place of the
// console and the vsock device; the container's root, a disk with the serial
// RootSerial that holds all of the image's layers in one UFS file system;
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

// ServeBase is Spec.Serve for a FreeBSD guest that makes an image's root:
// init unpacks the Layers' tars, each a disk with the serial LayerSerial(i),
// bottom first, onto the disk RootSerial, sends Exited and ends.
const ServeBase = "base"

// FreeBSD is what only a FreeBSD guest's Spec says: what init does with the
// rescue program before it mounts anything.
type FreeBSD struct {
	// Format are the serials of disks to make a file system on, and Check
	// those of disks whose file system was not unmounted, to check first.
	Format []string `json:"format,omitempty"`
	Check  []string `json:"check,omitempty"`
	// Now is the host's time as the guest boots, in nanoseconds since the
	// epoch: the kernel knows no clock but what it is told, and a container
	// without Spec.ClockSync is told once.
	Now int64 `json:"now,omitempty"`
}
