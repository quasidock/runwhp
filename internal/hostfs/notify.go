package hostfs

import (
	"encoding/binary"
	"errors"
	"unicode/utf16"
)

// ReadDirectoryChangesW's actions.
const (
	actionAdded      = 1
	actionRemoved    = 2
	actionModified   = 3
	actionRenamedOld = 4
	actionRenamedNew = 5
)

// notifyEvent is one record ReadDirectoryChangesW or, with its extended
// information, ReadDirectoryChangesExW returned.
type notifyEvent struct {
	action uint32
	name   string // relative to the directory watched, with "\" between elements
	// The rest only extended records carry: the file's change time, in
	// FILETIME units, size, attributes and reparse tag, its 64-bit id and
	// its directory's.
	ext       bool
	changed   int64
	size      int64
	attrs     uint32
	tag       uint32
	id, dirID uint64
}

// Fixed parts of FILE_NOTIFY_INFORMATION and FILE_NOTIFY_EXTENDED_INFORMATION.
const (
	notifyHeader    = 12
	notifyExtHeader = 84
)

var errNotifyBad = errors.New("malformed directory change record")

// decodeNotify decodes a buffer of records, extended ones if ext.
func decodeNotify(b []byte, ext bool) ([]notifyEvent, error) {
	le := binary.LittleEndian
	head, nameLenAt := notifyHeader, 8
	if ext {
		head, nameLenAt = notifyExtHeader, 80
	}
	var evs []notifyEvent
	for off := 0; off < len(b); {
		r := b[off:]
		if len(r) < head {
			return evs, errNotifyBad
		}
		next := int(le.Uint32(r[0:]))
		nameLen := int(le.Uint32(r[nameLenAt:]))
		if nameLen%2 != 0 || head+nameLen > len(r) || next != 0 && (next < head+nameLen || next > len(r) || next%4 != 0) {
			return evs, errNotifyBad
		}
		u := make([]uint16, nameLen/2)
		for i := range u {
			u[i] = le.Uint16(r[head+2*i:])
		}
		e := notifyEvent{action: le.Uint32(r[4:]), name: string(utf16.Decode(u)), ext: ext}
		if ext {
			e.changed = int64(le.Uint64(r[24:]))
			e.size = int64(le.Uint64(r[48:]))
			e.attrs = le.Uint32(r[56:])
			e.tag = le.Uint32(r[60:])
			e.id = le.Uint64(r[64:])
			e.dirID = le.Uint64(r[72:])
		}
		evs = append(evs, e)
		if next == 0 {
			break
		}
		off += next
	}
	return evs, nil
}

// encodeNotify builds a buffer of records, for tests.
func encodeNotify(evs []notifyEvent, ext bool) []byte {
	le := binary.LittleEndian
	head, nameLenAt := notifyHeader, 8
	if ext {
		head, nameLenAt = notifyExtHeader, 80
	}
	var b []byte
	for i, e := range evs {
		u := utf16.Encode([]rune(e.name))
		size := (head + 2*len(u) + 3) &^ 3
		r := make([]byte, size)
		if i < len(evs)-1 {
			le.PutUint32(r[0:], uint32(size))
		}
		le.PutUint32(r[4:], e.action)
		le.PutUint32(r[nameLenAt:], uint32(2*len(u)))
		for j, c := range u {
			le.PutUint16(r[head+2*j:], c)
		}
		if ext {
			le.PutUint64(r[24:], uint64(e.changed))
			le.PutUint64(r[48:], uint64(e.size))
			le.PutUint32(r[56:], e.attrs)
			le.PutUint32(r[60:], e.tag)
			le.PutUint64(r[64:], e.id)
			le.PutUint64(r[72:], e.dirID)
		}
		b = append(b, r...)
	}
	return b
}
