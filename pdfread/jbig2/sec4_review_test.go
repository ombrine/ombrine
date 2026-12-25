package jbig2

import (
	"encoding/binary"
	"errors"
	"testing"
)

func sec4SegHeader(num uint32, typ byte, dataLen uint32) []byte {
	var h []byte
	h = binary.BigEndian.AppendUint32(h, num)
	h = append(h, typ&0x3f) // flags: short page assoc (1 byte), type in low 6 bits
	h = append(h, 0)        // 0 referred-to segments
	h = append(h, 1)        // page 1
	h = binary.BigEndian.AppendUint32(h, dataLen)
	return h
}

// PDF-C5a: segTables segments (type 53) must be charged against the decoder budget.
func TestSec4SegTablesBudgeted(t *testing.T) {
	// One segTables payload with htps=1, htrs=1, low=0, high=65536 (65536 lines -> ~2 MiB).
	payload := make([]byte, 9+16384+4)
	payload[0] = 0 // oob=0, htps=1 (0), htrs=1 (0)
	binary.BigEndian.PutUint32(payload[1:5], 0)
	binary.BigEndian.PutUint32(payload[5:9], 65536)

	var stream []byte
	for i := uint32(1); i <= 40; i++ {
		stream = append(stream, sec4SegHeader(i, segTables, uint32(len(payload)))...)
		stream = append(stream, payload...)
	}
	_, _, _, err := Decode(stream, nil, Options{MaxPixels: 1 << 20})
	if !errors.Is(err, ErrTooLarge) {
		t.Errorf("Decode with 40 2-MiB segTables segments under 1M-pixel cap: err=%v, want ErrTooLarge", err)
	}
}

// PDF-C5b: retained symbol-dictionary MQ contexts (gbStats/grStats) must be charged against pixel budget.
func TestSec4RetainedContextBudgeted(t *testing.T) {
	// Symbol dict segment: template=0 (65536 B gbStats), rtemplate=0 (1024 B grStats),
	// ctxRetained=true (bit 9), huff=false, numEx=0, numNew=0.
	// Flags (2 bytes) + 8 AT bytes (template 0) + numEx(4) + numNew(4) = 18 bytes.
	payload := make([]byte, 18)
	binary.BigEndian.PutUint16(payload[0:2], 1<<9) // SDHuff=0, template=0, ctxRetained=1

	var stream []byte
	for i := uint32(1); i <= 200; i++ {
		stream = append(stream, sec4SegHeader(i, segSymbolDict, uint32(len(payload)))...)
		stream = append(stream, payload...)
	}
	// 200 * 66 KiB = ~13 MiB of retained contexts under a 1 MiB (8M pixel? No, 1M pixel = 128 KiB) cap.
	_, _, _, err := Decode(stream, nil, Options{MaxPixels: 1 << 20})
	if !errors.Is(err, ErrTooLarge) {
		t.Errorf("Decode with 200 retained-context symbol dicts under 1M-pixel cap: err=%v, want ErrTooLarge", err)
	}
}

// Review finding #10: a minimal 1-line custom Huffman table must not be charged
// 256 lines (8 KiB / 65,536 px) on iteration 0 and fail under a small budget.
func TestSec4SmallHuffmanTableSmallBudget(t *testing.T) {
	// 1-line custom table: oob=0, htps=1, htrs=1, low=0, high=1.
	// Bits needed: 1 table line (pl=1, rl=0 -> 0b10), lower (pl=0 -> 0), upper (pl=0 -> 0).
	payload := make([]byte, 10)
	payload[0] = 0 // oob=0, htps=1, htrs=1
	binary.BigEndian.PutUint32(payload[1:5], 0)
	binary.BigEndian.PutUint32(payload[5:9], 1)
	payload[9] = 0x80 // pl=1, rl=0, lower pl=0, upper pl=0

	var stream []byte
	stream = append(stream, sec4SegHeader(1, segTables, uint32(len(payload)))...)
	stream = append(stream, payload...)
	stream = append(stream, sec4SegHeader(2, segEndOfFile, 0)...)

	_, _, _, err := Decode(stream, nil, Options{MaxPixels: 4096})
	if errors.Is(err, ErrTooLarge) {
		t.Errorf("minimal 1-line custom Huffman table failed with ErrTooLarge under 4096-pixel budget: %v", err)
	}
}
