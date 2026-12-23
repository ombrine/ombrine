package vp9

import (
	"encoding/binary"
	"path/filepath"
	"testing"

	"browser/media"
	"browser/media/codec/video"
)

// fuzzOptions keeps fuzzed frames small enough for a useful exec rate.
var fuzzOptions = video.Options{MaxWidth: 1024, MaxHeight: 1024, MaxPixels: 512 * 512}

func addClipSeeds(f *testing.F, perSample bool) [][]media.Sample {
	var all [][]media.Sample
	for _, name := range testClips {
		s, err := readSamples(filepath.Join("testdata", name+".ivf"))
		if err != nil {
			f.Fatal(err)
		}
		all = append(all, s)
		if perSample {
			for i, x := range s {
				if i < 3 {
					f.Add(x.Data)
				}
			}
		}
	}
	return all
}

// FuzzDecode decodes one sample (frame or superframe) on a fresh decoder.
func FuzzDecode(f *testing.F) {
	addClipSeeds(f, true)
	f.Fuzz(func(t *testing.T, data []byte) {
		o := fuzzOptions
		o.Threads = 1 + len(data)%3
		d := New(o)
		defer d.Close()
		fr, _ := d.Decode(media.Sample{Data: data})
		for _, x := range fr {
			x.Release()
		}
	})
}

// splitSeq splits fuzz input into samples: [u16 length][bytes]...
func splitSeq(data []byte) [][]byte {
	var out [][]byte
	for len(data) >= 2 && len(out) < 16 {
		n := int(binary.LittleEndian.Uint16(data))
		data = data[2:]
		if n > len(data) {
			n = len(data)
		}
		out = append(out, data[:n])
		data = data[n:]
	}
	return out
}

func joinSeq(samples []media.Sample, max int) []byte {
	var b []byte
	for i, s := range samples {
		if i >= max || len(s.Data) > 0xffff {
			break
		}
		b = binary.LittleEndian.AppendUint16(b, uint16(len(s.Data)))
		b = append(b, s.Data...)
	}
	return b
}

// FuzzDecodeSequence decodes a sequence of samples on one decoder (with
// an occasional Flush), exercising references, adaptation, resizing and
// error recovery.
func FuzzDecodeSequence(f *testing.F) {
	for _, s := range addClipSeeds(f, false) {
		f.Add(joinSeq(s, 6))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		o := fuzzOptions
		o.MaxPixels = 256 * 256
		if len(data) > 0 {
			o.Threads = 1 + int(data[0]%4)
		}
		d := New(o)
		defer d.Close()
		for i, s := range splitSeq(data) {
			fr, _ := d.Decode(media.Sample{Data: s})
			for _, x := range fr {
				x.Release()
			}
			if len(s) > 0 && s[0] == 0xff && i%5 == 4 {
				d.Flush()
			}
		}
	})
}

// FuzzHeaders parses the uncompressed and compressed headers only.
func FuzzHeaders(f *testing.F) {
	addClipSeeds(f, true)
	f.Fuzz(func(t *testing.T, data []byte) {
		d := New(fuzzOptions)
		defer d.Close()
		d.needKey = false
		var h frameHeader
		if err := d.parseUncompressedHeader(data, &h); err != nil || h.showExisting {
			return
		}
		if h.headerSize+h.compressedSize > len(data) {
			return
		}
		d.cur = d.fc[h.contextIdx]
		if !d.cur.initialized {
			return
		}
		fs := d.prepareFrame(&h)
		if err := d.readCompressedHeader(data[h.headerSize:h.headerSize+h.compressedSize], &h, fs); err != nil {
			return
		}
		_ = d.setupFrame(fs, data[h.headerSize+h.compressedSize:])
	})
}
