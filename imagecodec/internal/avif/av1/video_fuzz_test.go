package av1

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"browser/imagecodec/internal/common"
)

// fuzzVideoOptions keeps fuzz iterations cheap: frames up to 512x512.
func fuzzVideoOptions(threads int) VideoOptions {
	return VideoOptions{
		Options: Options{Limits: common.Limits{MaxWidth: 512, MaxHeight: 512, MaxPixels: 512 * 512}},
		Threads: threads,
	}
}

// splitFuzzTUs splits fuzz input into temporal units: byte 0 selects the
// thread count, then each unit is a 2-byte big-endian length followed by
// that many bytes (the last unit takes whatever remains).
func splitFuzzTUs(data []byte) (threads int, tus [][]byte) {
	if len(data) == 0 {
		return 1, nil
	}
	threads = 1 + int(data[0]&1)
	data = data[1:]
	for len(data) > 0 && len(tus) < 32 {
		if len(data) < 2 {
			tus = append(tus, data)
			break
		}
		n := int(binary.BigEndian.Uint16(data))
		data = data[2:]
		if n > len(data) {
			n = len(data)
		}
		tus = append(tus, data[:n])
		data = data[n:]
	}
	return threads, tus
}

// joinFuzzTUs is the inverse of splitFuzzTUs (for seeds).
func joinFuzzTUs(threads int, tus [][]byte) []byte {
	out := []byte{byte(threads - 1)}
	for _, tu := range tus {
		if len(tu) > 0xffff {
			tu = tu[:0xffff]
		}
		out = binary.BigEndian.AppendUint16(out, uint16(len(tu)))
		out = append(out, tu...)
	}
	return out
}

// Run with a short minimization time; the default 60 s minimization of each
// new input stalls the exec counter and looks like a hang:
//
//	go test -run '^$' -fuzz '^FuzzVideoDecode$' -fuzztime 30s -fuzzminimizetime 2s -parallel 2 ./imagecodec/internal/avif/av1/
//
// fuzzHangLimit bounds one fuzz input. Go's fuzzer has no per-input
// timeout; a panic on another goroutine kills the worker so the input is
// saved as a crasher.
const fuzzHangLimit = 30 * time.Second

func watchdog(data []byte) *time.Timer {
	return time.AfterFunc(fuzzHangLimit, func() {
		buf := make([]byte, 1<<20)
		buf = buf[:runtime.Stack(buf, true)]
		panic(fmt.Sprintf("av1 fuzz: input of %d bytes ran longer than %v\n%s", len(data), fuzzHangLimit, buf))
	})
}

// FuzzVideoDecode feeds a sequence of temporal units to one VideoDecoder:
// no input may panic or hang, and returned frames must be well formed.
//
// With $AV1_VECTORS set, the first temporal units of the small vectors
// there (and of av1-*.ivf clips up to 352x288) are added as seeds, which
// gets the fuzzer into inter frames quickly.
func FuzzVideoDecode(f *testing.F) {
	f.Add(joinFuzzTUs(1, nil))
	if dir := os.Getenv("AV1_VECTORS"); dir != "" {
		names, _ := filepath.Glob(filepath.Join(dir, "av1-*.ivf"))
		for i, name := range names {
			data, err := os.ReadFile(name)
			if err != nil || len(data) > 200<<10 {
				continue
			}
			tus, err := readIVF(data)
			if err != nil || len(tus) == 0 {
				continue
			}
			tus = tus[:min(len(tus), 6)]
			f.Add(joinFuzzTUs(1+i%2, tus))
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		defer watchdog(data).Stop()
		threads, tus := splitFuzzTUs(data)
		v := NewVideoDecoder(fuzzVideoOptions(threads))
		defer v.Close()
		for i, tu := range tus {
			frs, _ := v.Decode(tu)
			for _, fr := range frs {
				checkVideoFrame(t, fr)
				fr.Release()
			}
			if i == len(tus)/2 && data[0]&2 != 0 {
				v.Reset()
			}
		}
	})
}

// FuzzVideoHeaders feeds one OBU stream as configOBUs and as a temporal
// unit (sequence / frame header parsing paths).
func FuzzVideoHeaders(f *testing.F) {
	f.Add([]byte{0x12, 0x00, 0x0a, 0x0b, 0x00, 0x00, 0x00, 0x24, 0xc4, 0xff, 0xdf, 0x00, 0x68, 0x02})
	f.Fuzz(func(t *testing.T, data []byte) {
		defer watchdog(data).Stop()
		v := NewVideoDecoder(fuzzVideoOptions(1))
		defer v.Close()
		_ = v.SetSequenceHeader(data)
		_ = v.SequenceInfo()
		for i := 0; i < 2; i++ {
			frs, _ := v.Decode(data)
			for _, fr := range frs {
				checkVideoFrame(t, fr)
				fr.Release()
			}
		}
	})
}

func checkVideoFrame(t *testing.T, fr *Frame) {
	if fr.Width <= 0 || fr.Height <= 0 || fr.Width > 512 || fr.Height > 512 {
		t.Fatalf("bad frame size %dx%d", fr.Width, fr.Height)
	}
	np := 3
	if fr.Mono {
		np = 1
	}
	for p := 0; p < np; p++ {
		w, h := fr.PlaneWidth(p), fr.PlaneHeight(p)
		if fr.Stride[p] < w || len(fr.Planes[p]) < (h-1)*fr.Stride[p]+w {
			t.Fatalf("plane %d too small: %d < %dx%d stride %d", p, len(fr.Planes[p]), w, h, fr.Stride[p])
		}
	}
}
