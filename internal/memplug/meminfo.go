package memplug

import (
	"bytes"
	"strconv"
)

// The memory.stat counters a container's meminfo shows.
const (
	statAnon = iota
	statFile
	statShmem
	statFileMapped
	statFileDirty
	statFileWriteback
	statActiveAnon
	statInactiveAnon
	statActiveFile
	statInactiveFile
	statUnevictable
	statSlabReclaimable
	statSlabUnreclaimable
	statKernelStack
	statPagetables
	statSecPagetables
	statPercpu
	statAnonTHP
	statShmemTHP
	statFileTHP
	statCounters
)

// statCounter is the index of memory.stat's counter name, or -1.
func statCounter(name []byte) int {
	switch string(name) {
	case "anon":
		return statAnon
	case "file":
		return statFile
	case "shmem":
		return statShmem
	case "file_mapped":
		return statFileMapped
	case "file_dirty":
		return statFileDirty
	case "file_writeback":
		return statFileWriteback
	case "active_anon":
		return statActiveAnon
	case "inactive_anon":
		return statInactiveAnon
	case "active_file":
		return statActiveFile
	case "inactive_file":
		return statInactiveFile
	case "unevictable":
		return statUnevictable
	case "slab_reclaimable":
		return statSlabReclaimable
	case "slab_unreclaimable":
		return statSlabUnreclaimable
	case "kernel_stack":
		return statKernelStack
	case "pagetables":
		return statPagetables
	case "sec_pagetables":
		return statSecPagetables
	case "percpu":
		return statPercpu
	case "anon_thp":
		return statAnonTHP
	case "shmem_thp":
		return statShmemTHP
	case "file_thp":
		return statFileTHP
	}
	return -1
}

// Meminfo is a container's /proc/meminfo, made from the guest's, meminfo,
// for a container of limit bytes whose cgroup uses current bytes, as its
// memory.current gives them, and counts what its memory.stat, stat, says.
//
// In a guest that grows, the guest's own MemTotal is what it has now,
// 256 MiB at first, and a program that sizes itself from it, kubelet sizing
// its node among them, comes out small. So, as LXCFS does, the container's
// MemTotal is its limit, its MemFree what of the limit its cgroup does not
// use, and the lines its cgroup counts are the cgroup's: what it caches,
// maps, holds anonymous and on its LRU lists, and its kernel's slab, stacks
// and page tables. Every other line is the guest's, in the guest's order.
// A limit of 0 leaves meminfo as it is.
//
// init makes it at each open of the file, so it parses each input once.
func Meminfo(meminfo, stat []byte, limit, current uint64) []byte {
	if limit == 0 {
		return meminfo
	}
	var s [statCounters]uint64
	for line := range bytes.Lines(stat) {
		name, value, ok := bytes.Cut(line, []byte(" "))
		if !ok {
			continue
		}
		if i := statCounter(name); i >= 0 {
			s[i] = atou(value)
		}
	}
	free := limit - min(current, limit)
	file, shmem := s[statFile], s[statShmem]
	reclaimable := file - min(shmem, file) + s[statSlabReclaimable]
	value := func(name []byte) (uint64, bool) {
		switch string(name) {
		case "MemTotal":
			return limit, true
		case "MemFree":
			return free, true
		case "MemAvailable":
			return min(limit, free+reclaimable), true
		case "Buffers", "SwapCached":
			return 0, true
		case "Cached":
			return file, true
		case "Active":
			return s[statActiveAnon] + s[statActiveFile], true
		case "Inactive":
			return s[statInactiveAnon] + s[statInactiveFile], true
		case "Active(anon)":
			return s[statActiveAnon], true
		case "Inactive(anon)":
			return s[statInactiveAnon], true
		case "Active(file)":
			return s[statActiveFile], true
		case "Inactive(file)":
			return s[statInactiveFile], true
		case "Unevictable":
			return s[statUnevictable], true
		case "Dirty":
			return s[statFileDirty], true
		case "Writeback":
			return s[statFileWriteback], true
		case "AnonPages":
			return s[statAnon], true
		case "Mapped":
			return s[statFileMapped], true
		case "Shmem":
			return shmem, true
		case "KReclaimable", "SReclaimable":
			return s[statSlabReclaimable], true
		case "Slab":
			return s[statSlabReclaimable] + s[statSlabUnreclaimable], true
		case "SUnreclaim":
			return s[statSlabUnreclaimable], true
		case "KernelStack":
			return s[statKernelStack], true
		case "PageTables":
			return s[statPagetables], true
		case "SecPageTables":
			return s[statSecPagetables], true
		case "Percpu":
			return s[statPercpu], true
		case "AnonHugePages":
			return s[statAnonTHP], true
		case "ShmemHugePages":
			return s[statShmemTHP], true
		case "FileHugePages":
			return s[statFileTHP], true
		case "CommitLimit":
			// The kernel's, for a machine of the limit's RAM without swap,
			// at the default overcommit_ratio of 50.
			return limit / 2, true
		}
		return 0, false
	}
	out := make([]byte, 0, len(meminfo)+64)
	for line := range bytes.Lines(meminfo) {
		name, rest, ok := bytes.Cut(line, []byte(":"))
		if !ok {
			out = append(out, line...)
			continue
		}
		v, mapped := value(name)
		if !mapped || !bytes.HasSuffix(bytes.TrimRight(rest, "\n"), []byte(" kB")) {
			out = append(out, line...)
			continue
		}
		out = appendKB(out, name, v>>10)
	}
	return out
}

// appendKB appends a meminfo line as the kernel's show_val_kb writes it:
// the name and its colon in 16 columns, then the value in 8.
func appendKB(out, name []byte, kb uint64) []byte {
	out = append(out, name...)
	out = append(out, ':')
	for n := len(name) + 1; n < 16; n++ {
		out = append(out, ' ')
	}
	var buf [20]byte
	digits := strconv.AppendUint(buf[:0], kb, 10)
	for n := len(digits); n < 8; n++ {
		out = append(out, ' ')
	}
	out = append(out, digits...)
	return append(out, " kB\n"...)
}

// atou is the decimal number b starts with, after any spaces.
func atou(b []byte) uint64 {
	b = bytes.TrimLeft(b, " ")
	var n uint64
	for _, c := range b {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + uint64(c-'0')
	}
	return n
}
