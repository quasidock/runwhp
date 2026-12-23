package ufs

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

type memory []byte

func (m memory) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(m)) {
		return 0, io.EOF
	}
	n := copy(p, m[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (m memory) WriteAt(p []byte, off int64) (int, error) { return copy(m[off:], p), nil }

// fake is a disk with the headers of a file system of three groups, each of
// 2048 inodes, of which 256 are initialised.
func fake() memory {
	const fpg, cblkno, fsize, cgsize = 256, 24, 4096, 8192
	d := make(memory, 3*fpg*fsize)
	sb := d[superblock:]
	for at, v := range map[int]uint32{fsCblkno: cblkno, fsNcg: 3, fsFsize: fsize, fsCgsize: cgsize, fsIpg: 2048, fsFpg: fpg, fsMetackhash: ckCylgrp, fsMagic: sbMagic} {
		le.PutUint32(sb[at:], v)
	}
	for i := range 3 {
		cg := d[(i*fpg+cblkno)*fsize:][:cgsize]
		for at, v := range map[int]uint32{cgMagicAt: cgMagic, cgIndex: uint32(i), cgNiblk: 2048, cgInitediblk: 256, 300: 7 * uint32(i)} {
			le.PutUint32(cg[at:], v)
		}
		le.PutUint32(cg[cgCkhash:], hash(cg))
	}
	return d
}

// TestOffsets holds the offsets to what a C compiler gives for FreeBSD 15.2's
// struct fs and struct cg: the other tests make their disks with the same
// constants, and so do not see a wrong one.
func TestOffsets(t *testing.T) {
	for name, at := range map[string][2]int{
		"fs_cblkno": {fsCblkno, 12}, "fs_ncg": {fsNcg, 44}, "fs_fsize": {fsFsize, 52}, "fs_cgsize": {fsCgsize, 160},
		"fs_ipg": {fsIpg, 184}, "fs_fpg": {fsFpg, 188}, "fs_clean": {fsClean, 209}, "fs_metackhash": {fsMetackhash, 1308}, "fs_magic": {fsMagic, 1372},
		"cg_magic": {cgMagicAt, 4}, "cg_cgx": {cgIndex, 12}, "cg_niblk": {cgNiblk, 116}, "cg_initediblk": {cgInitediblk, 120}, "cg_ckhash": {cgCkhash, 132},
		"sizeof cg": {cgMin, 168},
	} {
		if at[0] != at[1] {
			t.Errorf("%s is taken from %d, and is at %d", name, at[0], at[1])
		}
	}
}

func TestInitInodes(t *testing.T) {
	d := fake()
	was := bytes.Clone(d)
	if err := InitInodes(d); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		at := (i*256 + 24) * 4096
		cg := d[at:][:8192]
		if n := le.Uint32(cg[cgInitediblk:]); n != 2048 {
			t.Errorf("group %d has %d inodes initialised", i, n)
		}
		if hash(cg) != le.Uint32(cg[cgCkhash:]) {
			t.Errorf("group %d does not match its check-hash", i)
		}
		copy(cg[cgInitediblk:], was[at+cgInitediblk:][:4])
		copy(cg[cgCkhash:], was[at+cgCkhash:][:4])
	}
	if !bytes.Equal(d, was) {
		t.Error("something else changed")
	}
	// Again changes nothing, and what is damaged is left alone.
	if err := InitInodes(fake()); err != nil {
		t.Error(err)
	}
	for name, at := range map[string]int{"magic": 24*4096 + cgMagicAt, "content": (256+24)*4096 + 300, "index": (512+24)*4096 + cgIndex} {
		d := fake()
		d[at] ^= 1
		if err := InitInodes(d); err == nil {
			t.Errorf("a group of another %s was taken", name)
		}
	}
	if err := InitInodes(make(memory, 1<<20)); !errors.Is(err, ErrNotUFS) {
		t.Errorf("zeros: %v", err)
	}
}

// TestHash checks the hash against one FreeBSD's kernel would make: CRC-32C
// of nothing but zeros is known.
func TestHash(t *testing.T) {
	// CRC-32C of 32 zero bytes is 8a9136aa (RFC 3720, B.4), inverted.
	z := make([]byte, 32)
	c := ^uint32(0)
	for _, b := range z {
		c = castagnoli[byte(c)^b] ^ c>>8
	}
	if c != ^uint32(0x8a9136aa) {
		t.Fatalf("the table gives %08x", ^c)
	}
	cg := make([]byte, 200)
	cg[cgCkhash] = 9 // which does not count
	c = ^uint32(0)
	for range cg {
		c = castagnoli[byte(c)] ^ c>>8
	}
	if got := hash(cg); got != c {
		t.Errorf("hash gives %08x, the kernel's way %08x", got, c)
	}
}

func TestClean(t *testing.T) {
	d := fake()
	if ok, err := Clean(d); ok || err != nil {
		t.Errorf("in use: %v, %v", ok, err)
	}
	d[superblock+fsClean] = 1
	if ok, err := Clean(d); !ok || err != nil {
		t.Errorf("unmounted: %v, %v", ok, err)
	}
	if _, err := Clean(make(memory, 1<<20)); !errors.Is(err, ErrNotUFS) {
		t.Errorf("zeros: %v", err)
	}
}
