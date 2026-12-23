package zstd

import (
	"encoding/binary"
	"math/bits"
)

// XXH64 (seed 0), used for the zstd content checksum.

const (
	prime64_1 = 11400714785074694791
	prime64_2 = 14029467366897019727
	prime64_3 = 1609587929392839161
	prime64_4 = 9650029242287828579
	prime64_5 = 2870177450012600261
)

func xxhRound(acc, input uint64) uint64 {
	acc += input * prime64_2
	acc = bits.RotateLeft64(acc, 31)
	return acc * prime64_1
}

func xxhMerge(acc, val uint64) uint64 {
	val = xxhRound(0, val)
	acc ^= val
	return acc*prime64_1 + prime64_4
}

// xxhash64 returns XXH64(b, 0).
func xxhash64(b []byte) uint64 {
	n := len(b)
	var h uint64
	if n >= 32 {
		v1 := uint64(prime64_1)
		v1 += prime64_2
		v2 := uint64(prime64_2)
		v3 := uint64(0)
		v4 := uint64(0)
		v4 -= prime64_1
		for len(b) >= 32 {
			v1 = xxhRound(v1, binary.LittleEndian.Uint64(b[0:]))
			v2 = xxhRound(v2, binary.LittleEndian.Uint64(b[8:]))
			v3 = xxhRound(v3, binary.LittleEndian.Uint64(b[16:]))
			v4 = xxhRound(v4, binary.LittleEndian.Uint64(b[24:]))
			b = b[32:]
		}
		h = bits.RotateLeft64(v1, 1) + bits.RotateLeft64(v2, 7) + bits.RotateLeft64(v3, 12) + bits.RotateLeft64(v4, 18)
		h = xxhMerge(h, v1)
		h = xxhMerge(h, v2)
		h = xxhMerge(h, v3)
		h = xxhMerge(h, v4)
	} else {
		h = prime64_5
	}
	h += uint64(n)
	for len(b) >= 8 {
		k := xxhRound(0, binary.LittleEndian.Uint64(b))
		h ^= k
		h = bits.RotateLeft64(h, 27)*prime64_1 + prime64_4
		b = b[8:]
	}
	if len(b) >= 4 {
		h ^= uint64(binary.LittleEndian.Uint32(b)) * prime64_1
		h = bits.RotateLeft64(h, 23)*prime64_2 + prime64_3
		b = b[4:]
	}
	for _, c := range b {
		h ^= uint64(c) * prime64_5
		h = bits.RotateLeft64(h, 11) * prime64_1
	}
	h ^= h >> 33
	h *= prime64_2
	h ^= h >> 29
	h *= prime64_3
	h ^= h >> 32
	return h
}

// xxh64 computes XXH64 (seed 0) incrementally, for the content checksum
// of a frame decoded block by block.
type xxh64 struct {
	v1, v2, v3, v4 uint64
	total          uint64
	mem            [32]byte
	n              int // bytes in mem
}

func (x *xxh64) reset() {
	x.v1 = prime64_1
	x.v1 += prime64_2
	x.v2 = prime64_2
	x.v3 = 0
	x.v4 = 0
	x.v4 -= prime64_1
	x.total = 0
	x.n = 0
}

func (x *xxh64) write(b []byte) {
	x.total += uint64(len(b))
	if x.n > 0 {
		k := copy(x.mem[x.n:], b)
		x.n += k
		b = b[k:]
		if x.n < 32 {
			return
		}
		x.stripes(x.mem[:])
		x.n = 0
	}
	if len(b) >= 32 {
		m := len(b) &^ 31
		x.stripes(b[:m])
		b = b[m:]
	}
	x.n = copy(x.mem[:], b)
}

func (x *xxh64) stripes(b []byte) {
	v1, v2, v3, v4 := x.v1, x.v2, x.v3, x.v4
	for len(b) >= 32 {
		v1 = xxhRound(v1, binary.LittleEndian.Uint64(b[0:]))
		v2 = xxhRound(v2, binary.LittleEndian.Uint64(b[8:]))
		v3 = xxhRound(v3, binary.LittleEndian.Uint64(b[16:]))
		v4 = xxhRound(v4, binary.LittleEndian.Uint64(b[24:]))
		b = b[32:]
	}
	x.v1, x.v2, x.v3, x.v4 = v1, v2, v3, v4
}

func (x *xxh64) sum64() uint64 {
	var h uint64
	if x.total >= 32 {
		h = bits.RotateLeft64(x.v1, 1) + bits.RotateLeft64(x.v2, 7) + bits.RotateLeft64(x.v3, 12) + bits.RotateLeft64(x.v4, 18)
		h = xxhMerge(h, x.v1)
		h = xxhMerge(h, x.v2)
		h = xxhMerge(h, x.v3)
		h = xxhMerge(h, x.v4)
	} else {
		h = prime64_5
	}
	h += x.total
	b := x.mem[:x.n]
	for len(b) >= 8 {
		k := xxhRound(0, binary.LittleEndian.Uint64(b))
		h ^= k
		h = bits.RotateLeft64(h, 27)*prime64_1 + prime64_4
		b = b[8:]
	}
	if len(b) >= 4 {
		h ^= uint64(binary.LittleEndian.Uint32(b)) * prime64_1
		h = bits.RotateLeft64(h, 23)*prime64_2 + prime64_3
		b = b[4:]
	}
	for _, c := range b {
		h ^= uint64(c) * prime64_5
		h = bits.RotateLeft64(h, 11) * prime64_1
	}
	h ^= h >> 33
	h *= prime64_2
	h ^= h >> 29
	h *= prime64_3
	h ^= h >> 32
	return h
}
