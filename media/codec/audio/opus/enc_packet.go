// Copyright (c) 2011 Xiph.Org Foundation
// Written by Jean-Marc Valin
// Go port co-authored by Claude Opus 5.5 (Anthropic) for Ombrine
//
// Ported from libopus src/repacketizer.c (the subset the encoder needs:
// no self-delimited framing, no extensions); BSD-3-Clause, see doc.go.

package opus

// encodeSize writes an Opus frame length (1 or 2 bytes).
func encodeSize(size int, dst []byte) int {
	if size < 252 {
		dst[0] = byte(size)
		return 1
	}
	dst[0] = byte(252 + (size & 3))
	dst[1] = byte((size - int(dst[0])) >> 2)
	return 2
}

// repacketize is opus_repacketizer_out_range_impl for frames that share
// the TOC toc (all bits but the frame-count code): it writes one packet of
// at most maxlen bytes into data (which must not overlap frames) and,
// with pad, pads it to exactly maxlen bytes.
func repacketize(toc byte, frames [][]byte, data []byte, maxlen int, pad bool) (int, error) {
	count := len(frames)
	if count < 1 || count > maxFrames || maxlen > len(data) {
		return 0, ErrBadArg
	}
	toc &= 0xfc
	totSize := 0
	ptr := 0
	switch count {
	case 1:
		totSize += len(frames[0]) + 1
		if totSize > maxlen {
			return 0, ErrBufferTooSmall
		}
		data[ptr] = toc
		ptr++
	case 2:
		if len(frames[1]) == len(frames[0]) {
			totSize += 2*len(frames[0]) + 1
			if totSize > maxlen {
				return 0, ErrBufferTooSmall
			}
			data[ptr] = toc | 1
			ptr++
		} else {
			totSize += len(frames[0]) + len(frames[1]) + 2
			if len(frames[0]) >= 252 {
				totSize++
			}
			if totSize > maxlen {
				return 0, ErrBufferTooSmall
			}
			data[ptr] = toc | 2
			ptr++
			ptr += encodeSize(len(frames[0]), data[ptr:])
		}
	}
	if count > 2 || (pad && totSize < maxlen) {
		ptr = 0
		totSize = 0
		vbr := false
		for i := 1; i < count; i++ {
			if len(frames[i]) != len(frames[0]) {
				vbr = true
				break
			}
		}
		if vbr {
			totSize += 2
			for i := 0; i < count-1; i++ {
				totSize += 1 + len(frames[i])
				if len(frames[i]) >= 252 {
					totSize++
				}
			}
			totSize += len(frames[count-1])
			if totSize > maxlen {
				return 0, ErrBufferTooSmall
			}
			data[0] = toc | 3
			data[1] = byte(count) | 0x80
		} else {
			totSize += count*len(frames[0]) + 2
			if totSize > maxlen {
				return 0, ErrBufferTooSmall
			}
			data[0] = toc | 3
			data[1] = byte(count)
		}
		ptr = 2
		padAmount := 0
		if pad {
			padAmount = maxlen - totSize
		}
		if padAmount != 0 {
			data[1] |= 0x40
			nb255 := (padAmount - 1) / 255
			if totSize+nb255+1 > maxlen {
				return 0, ErrBufferTooSmall
			}
			for i := 0; i < nb255; i++ {
				data[ptr] = 255
				ptr++
			}
			data[ptr] = byte(padAmount - 255*nb255 - 1)
			ptr++
			totSize += padAmount
		}
		if vbr {
			for i := 0; i < count-1; i++ {
				ptr += encodeSize(len(frames[i]), data[ptr:])
			}
		}
	}
	for i := 0; i < count; i++ {
		ptr += copy(data[ptr:], frames[i])
	}
	if pad {
		clear(data[ptr:maxlen])
	}
	return totSize, nil
}

// packetPad is opus_packet_pad: it pads the length-byte packet in data to
// newLen bytes in place. scratch must hold length bytes.
func packetPad(data []byte, length, newLen int, scratch []byte) error {
	if length < 1 {
		return ErrBadArg
	}
	if length == newLen {
		return nil
	}
	if length > newLen || newLen > len(data) || length > len(scratch) {
		return ErrBadArg
	}
	cp := scratch[:length]
	copy(cp, data[:length])
	var p packet
	if err := parsePacket(cp, false, &p); err != nil {
		return err
	}
	_, err := repacketize(p.toc, p.frames[:p.count], data, newLen, true)
	return err
}
