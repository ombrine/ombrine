package wasm

// Intrinsics: functions of known modules recognised by an exact hash of
// their body and type and run as equivalent Go code.
//
// What is matched: the SHA-256 of a defined function's type (parameter
// and result types), its local declarations and its body bytes. Nothing
// else is consulted: not the module's name, URL, exports or data. Today
// the table holds OpenSSL 3.3's AES_encrypt and gcm_ghash_4bit as built
// by Emscripten for libdave (Discord's DAVE end-to-end encryption), in two
// variants that differ only in the address of their tables (Discord's
// production module and our own libdave build).
//
// Why it is safe: each Go implementation is a mechanical transliteration
// of that exact Wasm body (intrinsics_openssl.go). It reads the tables,
// key schedule and data from linear memory at the same addresses the body
// uses, in the same order, and writes the same bytes in the same order, so
// its effect does not depend on what the memory holds (hostile code may
// overwrite the tables: both paths then compute the same garbage). Before
// running, it checks that every address the call can touch is in bounds
// and that the arguments take the paths it implements (AES: rounds/2 >= 1;
// GHASH: a non-zero length that is a multiple of 16). Otherwise it returns
// false having changed nothing, and the interpreter runs the body, trapping
// with the same partial side effects as without intrinsics. The functions
// use no globals, calls or tables; they charge the Poll budget
// as they go (Store.bulkPoll), so a stop request still interrupts them.
//
// WASM_NO_INTRINSICS=1 in the environment turns them off; Module.plainIR
// (the reference path of the differential tests) does too.

import (
	"crypto/sha256"
	"encoding/binary"
	"os"
	"sync/atomic"

	"browser/wasm/internal/wazero/wasm"
)

// nativeFunc runs a recognised function: st holds its arguments (and
// receives its results), mem is the instance's memory 0. It returns false,
// having changed nothing, to have the function interpreted instead (any
// condition it does not handle exactly as the Wasm code would, such as an
// out-of-bounds access, which then traps in the interpreter). err is a
// poll abort (s.bulkPoll) only.
type nativeFunc func(s *Store, fc *fastCtx, inst *Instance, mem []byte, st []uint64) (bool, error)

var intrinsicsOn = os.Getenv("WASM_NO_INTRINSICS") == ""

// intrinsicRuns counts calls completed by an intrinsic (tests).
var intrinsicRuns atomic.Int64

type intrinsic struct {
	name  string
	sum   [32]byte // intrinsicSum of the function
	size  int      // body length (cheap prefilter)
	slots int      // max(params, results)
	fn    nativeFunc
}

// intrinsicSum hashes a function's type, local declarations and body.
func intrinsicSum(ft *wasm.FunctionType, locals []wasm.ValueType, body []byte) [32]byte {
	h := sha256.New()
	h.Write([]byte("browser/wasm intrinsic v1\x00"))
	var b [8]byte
	for _, list := range [][]wasm.ValueType{ft.Params, ft.Results, locals} {
		binary.LittleEndian.PutUint64(b[:], uint64(len(list)))
		h.Write(b[:])
		for _, t := range list {
			binary.LittleEndian.PutUint64(b[:], uint64(t))
			h.Write(b[:])
		}
	}
	binary.LittleEndian.PutUint64(b[:], uint64(len(body)))
	h.Write(b[:])
	h.Write(body)
	var s [32]byte
	h.Sum(s[:0])
	return s
}

func intrinsicHex(s string) (out [32]byte) {
	for i := range out {
		out[i] = intrinsicNibble(s[2*i])<<4 | intrinsicNibble(s[2*i+1])
	}
	return out
}

func intrinsicNibble(c byte) byte {
	if c >= 'a' {
		return c - 'a' + 10
	}
	return c - '0'
}

// Sums of the recognised functions (TestIntrinsicSums rebuilds them).
const (
	sumAESOurs   = "7232bb2cd13b38bea586ab6fbb486eb9a45aca7c87801537b97c7d8750c6fe04"
	sumAESProd   = "30d15b4dfaf759a86bd985ffa215e8c29e0c014e3a95c22b47f2e710917d602d"
	sumGHASHOurs = "99fdb2eae709a9912c4c5f743c4a4572a865c2b382c631e04593ae0faa14a0e7"
	sumGHASHProd = "00d7893dfbc55d635da2c5d6f8f700debabd9d86afa5dc819abcb7509a1e0998"
)

// intrinsics lists the recognised functions.
var intrinsics = []intrinsic{
	{"AES_encrypt (libdave build)", intrinsicHex(sumAESOurs), 1278, 3, aesNative(&aesConsts{te: 165712})},
	{"AES_encrypt (Discord production)", intrinsicHex(sumAESProd), 1278, 3, aesNative(&aesConsts{te: 166592})},
	{"gcm_ghash_4bit (libdave build)", intrinsicHex(sumGHASHOurs), 384, 4, ghashNative(&ghashConsts{rem: 290192})},
	{"gcm_ghash_4bit (Discord production)", intrinsicHex(sumGHASHProd), 384, 4, ghashNative(&ghashConsts{rem: 291072})},
}

// matchIntrinsic returns the Go implementation of defined function idx of
// m, if its body and type match a known function exactly, and the number
// of slots it uses (max of parameters and results).
func matchIntrinsic(m *Module, idx uint32) (nativeFunc, int) {
	if k := matchIntrinsicEntry(m, idx); k != nil {
		return k.fn, k.slots
	}
	return nil, 0
}

func matchIntrinsicEntry(m *Module, idx uint32) *intrinsic {
	// Never run Go intrinsics on shared memory: concurrent writes by
	// another agent would violate pre-checked bounds and data-race rules.
	if !intrinsicsOn || m == nil || m.raw == nil || m.memShared || int(idx) >= len(m.raw.CodeSection) || int(idx) >= len(m.raw.FunctionSection) {
		return nil
	}
	code := &m.raw.CodeSection[idx]
	cand := false
	for i := range intrinsics {
		cand = cand || intrinsics[i].size == len(code.Body)
	}
	ti := m.raw.FunctionSection[idx]
	if !cand || int(ti) >= len(m.raw.TypeSection) {
		return nil
	}
	sum := intrinsicSum(&m.raw.TypeSection[ti], code.LocalTypes, code.Body)
	for i := range intrinsics {
		if intrinsics[i].sum == sum {
			return &intrinsics[i]
		}
	}
	return nil
}

// intrinsicIn reports whether [a, a+n) lies in a memory of size size
// (64-bit arithmetic: no i32 wrap-around).
func intrinsicIn(size uint64, a uint32, n uint64) bool { return uint64(a)+n <= size }

// ---- OpenSSL AES_encrypt(in, out, key) ----

type aesConsts struct {
	te uint32 // Te0..Te3: 4 KiB of tables at te (te+1024 Te0-like, ...)
}

func aesNative(c *aesConsts) nativeFunc {
	return func(s *Store, fc *fastCtx, inst *Instance, mem []byte, st []uint64) (bool, error) {
		in, out, key := uint32(st[0]), uint32(st[1]), uint32(st[2])
		size := uint64(len(mem))
		if !intrinsicIn(size, in, 16) || !intrinsicIn(size, out, 16) || !intrinsicIn(size, key, 244) ||
			!intrinsicIn(size, c.te, 4096) {
			return false, nil
		}
		// The body's loop runs rounds>>1 (arithmetic shift) times; for
		// r <= 0 it would walk the key schedule until it traps.
		r := int32(binary.LittleEndian.Uint32(mem[uint64(key)+240:])) >> 1
		if r < 1 || uint64(key)+32*uint64(r)+16 > size {
			return false, nil
		}
		// Real keys have 5..7; huge counts (hostile) stay interpreted,
		// polling as they go.
		if r > 1<<16 {
			return false, nil
		}
		if err := s.bulkPoll(fc, inst, uint64(r)); err != nil {
			return false, err
		}
		opensslAESEncrypt(mem, c, in, out, key, uint32(r))
		intrinsicRuns.Add(1)
		return true, nil
	}
}

// ---- OpenSSL gcm_ghash_4bit(Xi, Htable, inp, len) ----

const ghashChunk = 4096

type ghashConsts struct {
	rem uint32 // rem_4bit: 16 entries of 4 bytes (i64.load32_u) at rem
}

func ghashNative(c *ghashConsts) nativeFunc {
	return func(s *Store, fc *fastCtx, inst *Instance, mem []byte, st []uint64) (bool, error) {
		xi, ht, inp, n := uint32(st[0]), uint32(st[1]), uint32(st[2]), uint32(st[3])
		size := uint64(len(mem))
		// The body is a do-while loop until len-16k == 0: other lengths
		// run until the input pointer leaves memory.
		if n == 0 || n%16 != 0 || !intrinsicIn(size, xi, 16) || !intrinsicIn(size, ht, 256) ||
			!intrinsicIn(size, inp, uint64(n)) || !intrinsicIn(size, c.rem, 64) {
			return false, nil
		}
		// Chunks of 256 blocks, charging the Poll budget about as the
		// interpreter would (17 back-edges per block) before each. Running
		// the body on consecutive chunks is equivalent to one run: between
		// blocks its only state besides Xi in memory is the byte it has
		// just stored at Xi+15, which it reloads on entry. A poll abort
		// between chunks leaves the instance interrupted (TrapInterrupted),
		// as an abort inside the interpreted loop would.
		for n > 0 {
			k := min(n, ghashChunk)
			if err := s.bulkPoll(fc, inst, uint64(k)); err != nil {
				return false, err
			}
			opensslGHASH4bit(mem, c, xi, ht, inp, k)
			inp += k
			n -= k
		}
		intrinsicRuns.Add(1)
		return true, nil
	}
}
