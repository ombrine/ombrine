package rtp

import "fmt"

// Video layers allocation header extension (libwebrtc
// "video-layers-allocation00"): which RTP streams, spatial and temporal
// layers a sender is producing, with target bitrates and resolutions.

var errVLA = fmt.Errorf("rtp: malformed video layers allocation: %w", errPayload)

// VLA bounds.
const (
	VLAMaxStreams  = 4
	VLAMaxSpatial  = 4
	VLAMaxTemporal = 4
)

// VLALayer is one active spatial layer of one RTP stream.
type VLALayer struct {
	Stream, Spatial int
	// TargetKbps is the cumulative target bitrate per temporal layer.
	TargetKbps    []uint32
	Width, Height int // 0 when the resolution part is absent
	FPS           int
}

// VideoLayersAllocation is a parsed extension value.
type VideoLayersAllocation struct {
	StreamIndex   int // the RTP stream of the packet carrying it
	Streams       int // number of RTP streams
	Layers        []VLALayer
	HasResolution bool
}

// ParseVideoLayersAllocation parses the extension value.
func ParseVideoLayersAllocation(b []byte) (VideoLayersAllocation, error) {
	var v VideoLayersAllocation
	if len(b) == 1 && b[0] == 0 {
		return v, nil // nothing sent
	}
	if len(b) < 1 {
		return v, errVLA
	}
	v.StreamIndex = int(b[0] >> 6)
	v.Streams = int(b[0]>>4&3) + 1
	if v.StreamIndex >= v.Streams {
		return v, errVLA
	}
	var bm [VLAMaxStreams]uint8
	off := 1
	common := b[0] & 0x0F
	if common != 0 {
		for i := 0; i < v.Streams; i++ {
			bm[i] = common
		}
	} else {
		n := (v.Streams + 1) / 2
		if len(b) < off+n {
			return v, errVLA
		}
		for i := 0; i < v.Streams; i++ {
			c := b[off+i/2]
			if i%2 == 0 {
				bm[i] = c >> 4
			} else {
				bm[i] = c & 0x0F
			}
		}
		off += n
	}
	// Temporal layer counts, 2 bits per active layer, padded to a byte.
	bit := 0
	for s := 0; s < v.Streams; s++ {
		for sl := 0; sl < VLAMaxSpatial; sl++ {
			if bm[s]&(1<<uint(sl)) == 0 {
				continue
			}
			if off+bit/8 >= len(b) {
				return v, errVLA
			}
			c := b[off+bit/8] >> (6 - uint(bit%8)) & 3
			bit += 2
			v.Layers = append(v.Layers, VLALayer{Stream: s, Spatial: sl, TargetKbps: make([]uint32, int(c)+1)})
		}
	}
	if len(v.Layers) == 0 {
		return v, errVLA
	}
	off += (bit + 7) / 8
	for i := range v.Layers {
		for t := range v.Layers[i].TargetKbps {
			x, n, ok := readLEB128(b[off:])
			if !ok {
				return v, errVLA
			}
			v.Layers[i].TargetKbps[t] = uint32(x)
			off += n
		}
	}
	if off == len(b) {
		return v, nil
	}
	if len(b)-off != 5*len(v.Layers) {
		return v, errVLA
	}
	v.HasResolution = true
	for i := range v.Layers {
		v.Layers[i].Width = int(b[off])<<8 | int(b[off+1]) + 1
		v.Layers[i].Height = int(b[off+2])<<8 | int(b[off+3]) + 1
		v.Layers[i].FPS = int(b[off+4])
		off += 5
	}
	return v, nil
}

// AppendVideoLayersAllocation writes v. Layers must be ordered by stream
// then spatial id.
func AppendVideoLayersAllocation(dst []byte, v *VideoLayersAllocation) ([]byte, error) {
	if len(v.Layers) == 0 {
		return append(dst, 0), nil
	}
	if v.Streams < 1 || v.Streams > VLAMaxStreams || v.StreamIndex < 0 || v.StreamIndex >= v.Streams {
		return dst, errVLA
	}
	var bm [VLAMaxStreams]uint8
	prev := -1
	for _, l := range v.Layers {
		if l.Stream < 0 || l.Stream >= v.Streams || l.Spatial < 0 || l.Spatial >= VLAMaxSpatial ||
			len(l.TargetKbps) < 1 || len(l.TargetKbps) > VLAMaxTemporal {
			return dst, errVLA
		}
		k := l.Stream*VLAMaxSpatial + l.Spatial
		if k <= prev {
			return dst, errVLA
		}
		prev = k
		bm[l.Stream] |= 1 << uint(l.Spatial)
	}
	same := true
	for i := 1; i < v.Streams; i++ {
		if bm[i] != bm[0] {
			same = false
		}
	}
	b0 := byte(v.StreamIndex)<<6 | byte(v.Streams-1)<<4
	if same && bm[0] != 0 {
		dst = append(dst, b0|bm[0])
	} else {
		dst = append(dst, b0)
		for i := 0; i < v.Streams; i += 2 {
			c := bm[i] << 4
			if i+1 < v.Streams {
				c |= bm[i+1]
			}
			dst = append(dst, c)
		}
	}
	var cur byte
	bit := 0
	for _, l := range v.Layers {
		cur |= byte(len(l.TargetKbps)-1) << (6 - uint(bit))
		bit += 2
		if bit == 8 {
			dst = append(dst, cur)
			cur, bit = 0, 0
		}
	}
	if bit > 0 {
		dst = append(dst, cur)
	}
	for _, l := range v.Layers {
		for _, k := range l.TargetKbps {
			dst = appendLEB128(dst, uint64(k))
		}
	}
	if v.HasResolution {
		for _, l := range v.Layers {
			if l.Width < 1 || l.Width > 65536 || l.Height < 1 || l.Height > 65536 || l.FPS < 0 || l.FPS > 255 {
				return dst, errVLA
			}
			dst = append(dst, byte((l.Width-1)>>8), byte(l.Width-1), byte((l.Height-1)>>8), byte(l.Height-1), byte(l.FPS))
		}
	}
	return dst, nil
}
