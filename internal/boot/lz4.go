package boot

import (
	"encoding/binary"
	"errors"
)

// lz4LegacyMagic begins an LZ4 stream in the legacy frame format, which is
// what the kernel's build compresses a bzImage's payload with.
const lz4LegacyMagic = 0x184c2102

var errLZ4 = errors.New("corrupt LZ4 data")

// unlz4Legacy decompresses an LZ4 legacy stream into size bytes: blocks,
// each its compressed length and its data, after the magic, which may come
// again between blocks. It stops once it has size bytes, as the kernel's
// build appends the decompressed size to the stream.
func unlz4Legacy(src []byte, size int) ([]byte, error) {
	out := make([]byte, 0, size)
	if len(src) < 4 || binary.LittleEndian.Uint32(src) != lz4LegacyMagic {
		return nil, errors.New("not an LZ4 legacy stream")
	}
	src = src[4:]
	for len(out) < size {
		if len(src) < 4 {
			return nil, errLZ4
		}
		n := binary.LittleEndian.Uint32(src)
		src = src[4:]
		if n == lz4LegacyMagic {
			continue
		}
		if uint64(n) > uint64(len(src)) {
			return nil, errLZ4
		}
		var err error
		if out, err = unlz4Block(out, src[:n], size); err != nil {
			return nil, err
		}
		src = src[n:]
	}
	if len(out) != size {
		return nil, errLZ4
	}
	return out, nil
}

// unlz4Block appends to dst what the LZ4 block src decompresses to, at
// most up to limit bytes in all.
func unlz4Block(dst, src []byte, limit int) ([]byte, error) {
	i := 0
	for i < len(src) {
		token := src[i]
		i++
		lit := int(token >> 4)
		if lit == 15 {
			for {
				if i >= len(src) {
					return nil, errLZ4
				}
				b := src[i]
				i++
				lit += int(b)
				if b != 255 {
					break
				}
			}
		}
		if lit > len(src)-i || lit > limit-len(dst) {
			return nil, errLZ4
		}
		dst = append(dst, src[i:i+lit]...)
		i += lit
		if i == len(src) {
			break // the last sequence has only literals
		}
		if i+2 > len(src) {
			return nil, errLZ4
		}
		offset := int(binary.LittleEndian.Uint16(src[i:]))
		i += 2
		match := int(token & 15)
		if match == 15 {
			for {
				if i >= len(src) {
					return nil, errLZ4
				}
				b := src[i]
				i++
				match += int(b)
				if b != 255 {
					break
				}
			}
		}
		match += 4
		if offset == 0 || offset > len(dst) || match > limit-len(dst) {
			return nil, errLZ4
		}
		start := len(dst) - offset
		if offset >= match {
			dst = append(dst, dst[start:start+match]...)
			continue
		}
		// The match overlaps what it writes: a pattern offset long
		// repeats, and each copy can take twice what the last did.
		for match > 0 {
			n := min(match, len(dst)-start)
			dst = append(dst, dst[start:start+n]...)
			match -= n
		}
	}
	return dst, nil
}
