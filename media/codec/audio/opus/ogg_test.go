package opus

import (
	"encoding/binary"
	"errors"
)

// oggPackets extracts the packets of the first logical stream of an Ogg
// file (test helper; the shipped Ogg demuxer lives in media/container).
// It returns the packets and the last page's granule position.
func oggPackets(b []byte) (pk [][]byte, granule int64, err error) {
	var cur []byte
	serial := uint32(0)
	first := true
	for len(b) > 0 {
		if len(b) < 27 || string(b[:4]) != "OggS" {
			return nil, 0, errors.New("bad ogg page")
		}
		nseg := int(b[26])
		if len(b) < 27+nseg {
			return nil, 0, errors.New("short ogg page")
		}
		s := binary.LittleEndian.Uint32(b[14:])
		g := int64(binary.LittleEndian.Uint64(b[6:]))
		lace := b[27 : 27+nseg]
		body := b[27+nseg:]
		total := 0
		for _, l := range lace {
			total += int(l)
		}
		if len(body) < total {
			return nil, 0, errors.New("short ogg body")
		}
		if first {
			serial, first = s, false
		}
		if s == serial {
			if g != -1 {
				granule = g
			}
			off := 0
			for _, l := range lace {
				cur = append(cur, body[off:off+int(l)]...)
				off += int(l)
				if l < 255 {
					pk = append(pk, cur)
					cur = nil
				}
			}
		}
		b = body[total:]
	}
	return pk, granule, nil
}
