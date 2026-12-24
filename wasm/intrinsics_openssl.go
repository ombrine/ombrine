// Code generated from the Wasm bodies of OpenSSL's AES_encrypt and
// gcm_ghash_4bit (OpenSSL 3.3.2 crypto/aes/aes_core.c and
// crypto/modes/gcm128.c, compiled by Emscripten for libdave) by a
// mechanical transliteration: one Go statement per Wasm statement, locals
// as variables, i32/i64 arithmetic with Wasm's wrap-around, loads and
// stores at the same addresses in the same order. The table addresses are
// parameters (c), the only difference between the recognised variants.
// The callers (intrinsics.go) check every address range first: nothing
// here can index out of bounds.
//
// aes_core.c: Copyright 2002-2022 The OpenSSL Project Authors. All Rights
// Reserved. Based on rijndael-alg-fst.c 3.0 by Vincent Rijmen, Antoon
// Bosselaers and Paulo Barreto (public domain).
// gcm128.c: Copyright 2010-2024 The OpenSSL Project Authors. All Rights
// Reserved.
// Licensed under the Apache License 2.0.
// Go port co-authored by Claude Opus 5.5 (Anthropic) for Ombrine.

package wasm

import (
	"encoding/binary"
	"math/bits"
)

// opensslAESEncrypt is AES_encrypt(in l0, out l1, key l2) with pre-validated
// half-rounds l11 (read once by the caller to prevent TOCTOU).
func opensslAESEncrypt(mem []byte, c *aesConsts, l0, l1, l2, l11 uint32) {
	var l3, l4, l5, l6, l7, l8, l9, l10 uint32
	l3 = binary.LittleEndian.Uint32(mem[uint64(l0)+12:])
	l7 = (binary.LittleEndian.Uint32(mem[uint64(l2)+12:]) ^ ((((l3 ^ bits.RotateLeft32(l3, -16)) & uint32(0xff00ff00)) >> 8) ^ bits.RotateLeft32(l3, -8)))
	l3 = binary.LittleEndian.Uint32(mem[uint64(l0)+8:])
	l8 = (binary.LittleEndian.Uint32(mem[uint64(l2)+8:]) ^ ((((l3 ^ bits.RotateLeft32(l3, -16)) & uint32(0xff00ff00)) >> 8) ^ bits.RotateLeft32(l3, -8)))
	l3 = binary.LittleEndian.Uint32(mem[uint64(l0)+4:])
	l9 = (binary.LittleEndian.Uint32(mem[uint64(l2)+4:]) ^ ((((l3 ^ bits.RotateLeft32(l3, -16)) & uint32(0xff00ff00)) >> 8) ^ bits.RotateLeft32(l3, -8)))
	l0 = binary.LittleEndian.Uint32(mem[uint64(l0):])
	l4 = (binary.LittleEndian.Uint32(mem[uint64(l2):]) ^ ((((l0 ^ bits.RotateLeft32(l0, -16)) & uint32(0xff00ff00)) >> 8) ^ bits.RotateLeft32(l0, -8)))
	l0 = l2
	l10 = l11
label:
	for {
		l3 = (binary.LittleEndian.Uint32(mem[uint64(l0)+28:]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l8&uint32(0xff))<<2)+(c.te+1024))):]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l9>>6)&uint32(0x3fc))+(c.te))):]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l4>>14)&uint32(0x3fc))+(c.te+3072))):]) ^ binary.LittleEndian.Uint32(mem[uint64((((l7>>22)&uint32(0x3fc))+(c.te+2048))):])))))
		l5 = (binary.LittleEndian.Uint32(mem[uint64(l0)+24:]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l9&uint32(0xff))<<2)+(c.te+1024))):]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l4>>6)&uint32(0x3fc))+(c.te))):]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l7>>14)&uint32(0x3fc))+(c.te+3072))):]) ^ binary.LittleEndian.Uint32(mem[uint64((((l8>>22)&uint32(0x3fc))+(c.te+2048))):])))))
		l6 = (binary.LittleEndian.Uint32(mem[uint64(l0)+20:]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l4&uint32(0xff))<<2)+(c.te+1024))):]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l7>>6)&uint32(0x3fc))+(c.te))):]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l8>>14)&uint32(0x3fc))+(c.te+3072))):]) ^ binary.LittleEndian.Uint32(mem[uint64((((l9>>22)&uint32(0x3fc))+(c.te+2048))):])))))
		l4 = (binary.LittleEndian.Uint32(mem[uint64(l0)+16:]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l7&uint32(0xff))<<2)+(c.te+1024))):]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l8>>6)&uint32(0x3fc))+(c.te))):]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l9>>14)&uint32(0x3fc))+(c.te+3072))):]) ^ binary.LittleEndian.Uint32(mem[uint64((((l4>>22)&uint32(0x3fc))+(c.te+2048))):])))))
		l10 = (l10 - uint32(0x1))
		if l10 != 0 {
			l7 = (binary.LittleEndian.Uint32(mem[uint64(l0)+44:]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l5&uint32(0xff))<<2)+(c.te+1024))):]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l6>>6)&uint32(0x3fc))+(c.te))):]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l4>>14)&uint32(0x3fc))+(c.te+3072))):]) ^ binary.LittleEndian.Uint32(mem[uint64((((l3>>22)&uint32(0x3fc))+(c.te+2048))):])))))
			l8 = (binary.LittleEndian.Uint32(mem[uint64(l0)+40:]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l6&uint32(0xff))<<2)+(c.te+1024))):]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l4>>6)&uint32(0x3fc))+(c.te))):]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l3>>14)&uint32(0x3fc))+(c.te+3072))):]) ^ binary.LittleEndian.Uint32(mem[uint64((((l5>>22)&uint32(0x3fc))+(c.te+2048))):])))))
			l9 = (binary.LittleEndian.Uint32(mem[uint64(l0)+36:]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l4&uint32(0xff))<<2)+(c.te+1024))):]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l3>>6)&uint32(0x3fc))+(c.te))):]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l5>>14)&uint32(0x3fc))+(c.te+3072))):]) ^ binary.LittleEndian.Uint32(mem[uint64((((l6>>22)&uint32(0x3fc))+(c.te+2048))):])))))
			l4 = (binary.LittleEndian.Uint32(mem[uint64(l0)+32:]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l3&uint32(0xff))<<2)+(c.te+1024))):]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l5>>6)&uint32(0x3fc))+(c.te))):]) ^ (binary.LittleEndian.Uint32(mem[uint64((((l6>>14)&uint32(0x3fc))+(c.te+3072))):]) ^ binary.LittleEndian.Uint32(mem[uint64((((l4>>22)&uint32(0x3fc))+(c.te+2048))):])))))
			l0 = (l0 + uint32(0x20))
			continue label
		}
		break
	}
	l0 = (l2 + (l11 << 5))
	l2 = (binary.LittleEndian.Uint32(mem[uint64(l0):]) ^ (uint32(mem[uint64((((l3&uint32(0xff))<<2)+(c.te+3072)))]) | (((uint32(mem[uint64((((l6>>14)&uint32(0x3fc))+(c.te+1024)))+2]) << 16) | (uint32(mem[uint64((((l4>>22)&uint32(0x3fc))+(c.te)))+3]) << 24)) | (uint32(mem[uint64((((l5>>6)&uint32(0x3fc))+(c.te+2048)))+1]) << 8))))
	binary.LittleEndian.PutUint32(mem[uint64(l1):], ((((l2 ^ bits.RotateLeft32(l2, -16)) & uint32(0xff00ff00)) >> 8) ^ bits.RotateLeft32(l2, -8)))
	l2 = (binary.LittleEndian.Uint32(mem[uint64(l0)+4:]) ^ (uint32(mem[uint64((((l4&uint32(0xff))<<2)+(c.te+3072)))]) | (((uint32(mem[uint64((((l5>>14)&uint32(0x3fc))+(c.te+1024)))+2]) << 16) | (uint32(mem[uint64((((l6>>22)&uint32(0x3fc))+(c.te)))+3]) << 24)) | (uint32(mem[uint64((((l3>>6)&uint32(0x3fc))+(c.te+2048)))+1]) << 8))))
	binary.LittleEndian.PutUint32(mem[uint64(l1)+4:], ((((l2 ^ bits.RotateLeft32(l2, -16)) & uint32(0xff00ff00)) >> 8) ^ bits.RotateLeft32(l2, -8)))
	l2 = (binary.LittleEndian.Uint32(mem[uint64(l0)+8:]) ^ (uint32(mem[uint64((((l6&uint32(0xff))<<2)+(c.te+3072)))]) | (((uint32(mem[uint64((((l3>>14)&uint32(0x3fc))+(c.te+1024)))+2]) << 16) | (uint32(mem[uint64((((l5>>22)&uint32(0x3fc))+(c.te)))+3]) << 24)) | (uint32(mem[uint64((((l4>>6)&uint32(0x3fc))+(c.te+2048)))+1]) << 8))))
	binary.LittleEndian.PutUint32(mem[uint64(l1)+8:], ((((l2 ^ bits.RotateLeft32(l2, -16)) & uint32(0xff00ff00)) >> 8) ^ bits.RotateLeft32(l2, -8)))
	l0 = (binary.LittleEndian.Uint32(mem[uint64(l0)+12:]) ^ (uint32(mem[uint64((((l5&uint32(0xff))<<2)+(c.te+3072)))]) | (((uint32(mem[uint64((((l4>>14)&uint32(0x3fc))+(c.te+1024)))+2]) << 16) | (uint32(mem[uint64((((l3>>22)&uint32(0x3fc))+(c.te)))+3]) << 24)) | (uint32(mem[uint64((((l6>>6)&uint32(0x3fc))+(c.te+2048)))+1]) << 8))))
	binary.LittleEndian.PutUint32(mem[uint64(l1)+12:], ((((l0 ^ bits.RotateLeft32(l0, -16)) & uint32(0xff00ff00)) >> 8) ^ bits.RotateLeft32(l0, -8)))
}

// opensslGHASH4bit is gcm_ghash_4bit(Xi l0, Htable l1, inp l2, len l3).
func opensslGHASH4bit(mem []byte, c *ghashConsts, l0, l1, l2, l3 uint32) {
	var l8, l9, l10 uint32
	var l4, l5, l6, l7 uint64
	l8 = uint32(mem[uint64(l0)+15])
label1:
	for {
		l9 = (uint32(mem[uint64(l2)+15]) ^ (l8 & uint32(0xff)))
		l8 = (l1 + ((l9 & uint32(0xf)) << 4))
		l7 = binary.LittleEndian.Uint64(mem[uint64(l8)+8:])
		l4 = binary.LittleEndian.Uint64(mem[uint64(l8):])
		l8 = uint32(0xf)
	label:
		for {
			l9 = (l1 + (l9 & uint32(0xfffffff0)))
			l5 = (binary.LittleEndian.Uint64(mem[uint64(l9):]) ^ (l4 >> 4))
			l6 = (l5 ^ (uint64(binary.LittleEndian.Uint32(mem[uint64((((uint32(l7)&uint32(0xf))<<2)+(c.rem))):])) << 32))
			l4 = (binary.LittleEndian.Uint64(mem[uint64(l9)+8:]) ^ ((l4 << 60) | (l7 >> 4)))
			if l8 != 0 {
				l8 = (l8 - uint32(0x1))
				l9 = (uint32(mem[uint64((l2+l8))]) ^ uint32(mem[uint64((l0+l8))]))
				l10 = (l1 + ((l9 & uint32(0xf)) << 4))
				l7 = (binary.LittleEndian.Uint64(mem[uint64(l10)+8:]) ^ ((l5 << 60) | (l4 >> 4)))
				l4 = ((binary.LittleEndian.Uint64(mem[uint64(l10):]) ^ (l6 >> 4)) ^ (uint64(binary.LittleEndian.Uint32(mem[uint64((((uint32(l4)&uint32(0xf))<<2)+(c.rem))):])) << 32))
				continue label
			}
			break
		}
		mem[uint64(l0)+7] = byte(l5)
		l8 = uint32(l4)
		mem[uint64(l0)+15] = byte(l8)
		mem[uint64(l0)+14] = byte((l4 >> 8))
		mem[uint64(l0)+13] = byte((l4 >> 16))
		mem[uint64(l0)+12] = byte((l4 >> 24))
		mem[uint64(l0)+11] = byte((l4 >> 32))
		mem[uint64(l0)+10] = byte((l4 >> 40))
		mem[uint64(l0)+9] = byte((l4 >> 48))
		mem[uint64(l0)+8] = byte((l4 >> 56))
		mem[uint64(l0)+6] = byte((l5 >> 8))
		mem[uint64(l0)+5] = byte((l5 >> 16))
		mem[uint64(l0)+4] = byte((l5 >> 24))
		mem[uint64(l0)+3] = byte((l6 >> 32))
		mem[uint64(l0)+2] = byte((l6 >> 40))
		mem[uint64(l0)+1] = byte((l6 >> 48))
		mem[uint64(l0)] = byte((l6 >> 56))
		l2 = (l2 + uint32(0x10))
		l3 = (l3 - uint32(0x10))
		if l3 != 0 {
			continue label1
		}
		break
	}
}
