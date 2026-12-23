package evilpeer

import "encoding/binary"

// RTPPacket builds an RTP packet (no extensions, no CSRCs).
func RTPPacket(pt byte, seq uint16, ts, ssrc uint32, marker bool, payload []byte) []byte {
	b := make([]byte, 12+len(payload))
	b[0] = 0x80
	b[1] = pt & 0x7f
	if marker {
		b[1] |= 0x80
	}
	binary.BigEndian.PutUint16(b[2:], seq)
	binary.BigEndian.PutUint32(b[4:], ts)
	binary.BigEndian.PutUint32(b[8:], ssrc)
	copy(b[12:], payload)
	return b
}

func rtcpHeader(count, pt byte, words int) []byte {
	b := make([]byte, 4, 4+4*words)
	b[0] = 0x80 | count
	b[1] = pt
	binary.BigEndian.PutUint16(b[2:], uint16(words))
	return b
}

// RTCPReceiverReport builds an RR from ssrc with one report block about
// media.
func RTCPReceiverReport(ssrc, media uint32, lost uint32) []byte {
	b := rtcpHeader(1, 201, 7)
	b = binary.BigEndian.AppendUint32(b, ssrc)
	b = binary.BigEndian.AppendUint32(b, media)
	b = binary.BigEndian.AppendUint32(b, 0xff<<24|lost&0xffffff)
	b = binary.BigEndian.AppendUint32(b, 0xffffffff)
	b = binary.BigEndian.AppendUint32(b, 0xffffffff)
	b = binary.BigEndian.AppendUint32(b, 0)
	return binary.BigEndian.AppendUint32(b, 0)
}

// RTCPPLI builds a Picture Loss Indication.
func RTCPPLI(ssrc, media uint32) []byte {
	b := rtcpHeader(1, 206, 2)
	b = binary.BigEndian.AppendUint32(b, ssrc)
	return binary.BigEndian.AppendUint32(b, media)
}

// RTCPFIR builds a Full Intra Request.
func RTCPFIR(ssrc, media uint32, seq byte) []byte {
	b := rtcpHeader(4, 206, 4)
	b = binary.BigEndian.AppendUint32(b, ssrc)
	b = binary.BigEndian.AppendUint32(b, 0)
	b = binary.BigEndian.AppendUint32(b, media)
	return append(b, seq, 0, 0, 0)
}

// RTCPNACK builds a generic NACK with n FCI entries, each asking for 17
// packets starting at pid.
func RTCPNACK(ssrc, media uint32, pid uint16, n int) []byte {
	b := rtcpHeader(1, 205, 2+n)
	b = binary.BigEndian.AppendUint32(b, ssrc)
	b = binary.BigEndian.AppendUint32(b, media)
	for i := 0; i < n; i++ {
		b = binary.BigEndian.AppendUint16(b, pid+uint16(17*i))
		b = binary.BigEndian.AppendUint16(b, 0xffff)
	}
	return b
}

// RTCPREMB builds a REMB with the given bitrate (mantissa/exponent
// encoded) for the listed SSRCs.
func RTCPREMB(ssrc uint32, bps uint64, ssrcs ...uint32) []byte {
	b := rtcpHeader(15, 206, 4+len(ssrcs))
	b = binary.BigEndian.AppendUint32(b, ssrc)
	b = binary.BigEndian.AppendUint32(b, 0)
	b = append(b, 'R', 'E', 'M', 'B')
	exp := byte(0)
	for bps >= 1<<18 {
		bps >>= 1
		exp++
	}
	b = append(b, byte(len(ssrcs)), exp<<2|byte(bps>>16), byte(bps>>8), byte(bps))
	for _, s := range ssrcs {
		b = binary.BigEndian.AppendUint32(b, s)
	}
	return b
}

// VP8KeyFrame builds a VP8 RTP payload (payload descriptor with S=1)
// whose key frame header announces width x height, followed by n bytes of
// filler as the first partition.
func VP8KeyFrame(width, height uint16, n int) []byte {
	b := []byte{0x10}
	size := uint32(n)
	tag := size<<5 | 1<<4 // key frame (bit 0 = 0), version 0, show_frame
	b = append(b, byte(tag), byte(tag>>8), byte(tag>>16))
	b = append(b, 0x9d, 0x01, 0x2a)
	b = binary.LittleEndian.AppendUint16(b, width&0x3fff)
	b = binary.LittleEndian.AppendUint16(b, height&0x3fff)
	for i := 0; i < n; i++ {
		b = append(b, byte(i*7))
	}
	return b
}
