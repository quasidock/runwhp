// Package ufs reads and prepares what runwhp needs to know of UFS2, the file
// system of FreeBSD containers' roots and volumes, which FreeBSD's own newfs
// makes: see its sys/ufs/ffs/fs.h.
package ufs

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
)

// ErrNotUFS means a disk has no UFS2 file system: a new one has none yet.
var ErrNotUFS = errors.New("the disk has no UFS file system")

const (
	superblock = 64 << 10 // where it is
	sbSize     = 4096     // what is read of it: whole sectors, as a disk takes them
	sbMagic    = 0x19540119
	cgMagic    = 0x090255

	// Where fields lie in struct fs.
	fsCblkno     = 12
	fsNcg        = 44
	fsFsize      = 52
	fsCgsize     = 160
	fsIpg        = 184
	fsFpg        = 188
	fsClean      = 209
	fsMetackhash = 1308
	fsFlags      = 1312
	fsMagic      = 1372

	ckCylgrp = 2     // in fs_metackhash: groups have a check-hash
	flagTrim = 0x400 // in fs_flags: the disk is told what is freed

	// And in struct cg.
	cgMagicAt    = 4
	cgIndex      = 12
	cgNiblk      = 116
	cgInitediblk = 120
	cgCkhash     = 132
	cgMin        = 168
)

var (
	le         = binary.LittleEndian
	castagnoli = crc32.MakeTable(crc32.Castagnoli)
)

func readSuper(r io.ReaderAt) ([]byte, error) {
	sb := make([]byte, sbSize)
	if _, err := r.ReadAt(sb, superblock); err != nil {
		return nil, err
	}
	if le.Uint32(sb[fsMagic:]) != sbMagic {
		return nil, ErrNotUFS
	}
	return sb, nil
}

// Clean reads whether the file system on a disk was unmounted when it was
// last used.
func Clean(r io.ReaderAt) (bool, error) {
	sb, err := readSuper(r)
	if err != nil {
		return false, err
	}
	return sb[fsClean] != 0, nil
}

// Trims reads whether the file system on a disk tells the disk what it has
// freed, as newfs -t or tunefs -t enable has it.
func Trims(r io.ReaderAt) (bool, error) {
	sb, err := readSuper(r)
	if err != nil {
		return false, err
	}
	return le.Uint32(sb[fsFlags:])&flagTrim != 0, nil
}

// Disk is what InitInodes changes.
type Disk interface {
	io.ReaderAt
	io.WriterAt
}

// InitInodes marks every inode of a file system just made as initialised, on
// a disk that was all zeros before: which is how an initialised inode that
// is not used looks.
//
// The kernel otherwise initialises inodes as it first needs them, and notes
// how far it got in the header of their cylinder group, which it writes up to
// 30 s later. Without soft updates nothing has that note reach the disk
// before the inodes past it are used, and fsck_ffs, after the machine
// stopped, takes them for unused: files that were synced were lost so.
func InitInodes(d Disk) error {
	sb, err := readSuper(d)
	if err != nil {
		return err
	}
	fsize, ncg, cgsize := int64(le.Uint32(sb[fsFsize:])), int64(le.Uint32(sb[fsNcg:])), le.Uint32(sb[fsCgsize:])
	fpg, cblkno, ipg := int64(le.Uint32(sb[fsFpg:])), int64(le.Uint32(sb[fsCblkno:])), le.Uint32(sb[fsIpg:])
	if fsize < 512 || cgsize < cgMin || cgsize > 64<<10 || ncg == 0 || ncg > 1<<20 {
		return fmt.Errorf("a file system of %d groups of %d bytes, in fragments of %d", ncg, cgsize, fsize)
	}
	hashed := le.Uint32(sb[fsMetackhash:])&ckCylgrp != 0
	// Whole sectors, as a disk takes them.
	cg := make([]byte, (cgsize+4095)&^4095)
	for i := range ncg {
		at := (i*fpg + cblkno) * fsize
		if _, err := d.ReadAt(cg, at); err != nil {
			return fmt.Errorf("reading cylinder group %d: %w", i, err)
		}
		if le.Uint32(cg[cgMagicAt:]) != cgMagic || le.Uint32(cg[cgIndex:]) != uint32(i) || le.Uint32(cg[cgNiblk:]) > ipg || le.Uint32(cg[cgInitediblk:]) > le.Uint32(cg[cgNiblk:]) {
			return fmt.Errorf("cylinder group %d is not one", i)
		}
		if hashed && hash(cg[:cgsize]) != le.Uint32(cg[cgCkhash:]) {
			return fmt.Errorf("cylinder group %d does not match its check-hash", i)
		}
		le.PutUint32(cg[cgInitediblk:], le.Uint32(cg[cgNiblk:]))
		if hashed {
			le.PutUint32(cg[cgCkhash:], hash(cg[:cgsize]))
		}
		if _, err := d.WriteAt(cg, at); err != nil {
			return fmt.Errorf("writing cylinder group %d: %w", i, err)
		}
	}
	return nil
}

// hash is a cylinder group's check-hash: its CRC-32C with the field that
// holds it zero, as the kernel works it out, which does not invert the
// result.
func hash(cg []byte) uint32 {
	c := crc32.Update(0, castagnoli, cg[:cgCkhash])
	c = crc32.Update(c, castagnoli, make([]byte, 4))
	return ^crc32.Update(c, castagnoli, cg[cgCkhash+4:])
}
