// Package mp4 parses ISO base media files (MP4, M4A, M4V, QuickTime-style
// MOV, fragmented MP4) for progressive playback (Open -> media.Demuxer)
// and the MSE "ISO BMFF byte stream format" (NewSegmentParser ->
// media.SegmentParser).
//
// All input is hostile: box sizes are checked against their container,
// counts against the bytes that hold them before anything is allocated,
// sample tables are expanded once in O(samples) with the total bounded
// by the file size and MaxSamples, and the incremental segment parser
// buffers at most one moov/moof box (capped) plus one sample.
//
// Timing follows Chromium's MP4 parser: sample times are converted from
// the track timescale to time.Duration, and the media time of the
// track's first non-empty edit (elst) is subtracted from every DTS/PTS,
// so a B-frame stream (ctts) or an AAC stream with priming starts
// presenting at 0 (priming samples get negative timestamps, as in
// Chromium; the pipeline drops output before 0).
package mp4

import (
	"bytes"
	"encoding/binary"
	"math"
	"time"

	"browser/media"
)

func init() {
	media.RegisterContainer(&media.ContainerFormat{
		Name: "mp4",
		// Chromium answers video/mp4, audio/mp4, audio/x-m4a and
		// video/x-m4v. video/quicktime is not a Chromium MIME type (MOV
		// files still play when sniffed or served as video/mp4).
		MIMETypes: []string{"video/mp4", "audio/mp4", "audio/x-m4a", "video/x-m4v"},
		Sniff:     Sniff,
		Open: func(src media.Source) (media.Demuxer, error) {
			d, err := Open(src)
			if err != nil {
				return nil, err
			}
			return d, nil
		},
		NewSegmentParser: func() media.SegmentParser { return NewSegmentParser() },
	})
}

// Limits (beyond the media package's).
const (
	// MaxMoovSize caps the moov box read into memory.
	MaxMoovSize = 64 << 20
	// MaxMoofSize caps one moof box.
	MaxMoofSize = 16 << 20
	// MaxSamples caps the expanded sample table of a non-fragmented file
	// (all tracks together) and the samples of one moof.
	MaxSamples = 1 << 22
	// maxPCMFrames groups PCM frames of one chunk into samples of at most
	// this many frames.
	maxPCMFrames = 4096
)

// imageBrands are HEIF/AVIF still-image brands: such files are images,
// not media.
var imageBrands = map[string]bool{"avif": true, "avis": true, "heic": true, "heix": true, "heim": true,
	"heis": true, "hevc": true, "hevx": true, "mif1": true, "msf1": true, "mif2": true}

// Sniff reports whether head looks like an ISO BMFF / QuickTime file.
func Sniff(head []byte) bool {
	if len(head) < 8 {
		return false
	}
	size := binary.BigEndian.Uint32(head)
	typ := string(head[4:8])
	switch typ {
	case "ftyp", "styp":
		if size < 12 || size%4 != 0 && size < 16 {
			return false
		}
		if len(head) < 12 {
			return true
		}
		if !imageBrands[string(head[8:12])] {
			return true
		}
		// An image major brand: media only if a compatible brand says so.
		end := int(size)
		if end > len(head) {
			end = len(head)
		}
		for i := 16; i+4 <= end; i += 4 {
			b := head[i : i+4]
			if bytes.HasPrefix(b, []byte("mp4")) || bytes.HasPrefix(b, []byte("iso")) && string(b) != "isom" ||
				string(b) == "dash" || string(b) == "M4V " || string(b) == "M4A " {
				return true
			}
		}
		return false
	case "moov":
		return size == 0 || size == 1 || size >= 8
	case "mdat", "wide", "free", "skip", "pnot":
		// QuickTime files without ftyp: require the next box to be a
		// plausible top-level box.
		if size < 8 || int64(size)+8 > int64(len(head)) {
			return false
		}
		switch string(head[size+4 : size+8]) {
		case "moov", "mdat", "wide", "free", "skip", "ftyp":
			return true
		}
	}
	return false
}

// ticksToDur converts t ticks of a timescale to a time.Duration without
// overflowing (saturating at the int64 range).
func ticksToDur(t int64, ts uint32) time.Duration {
	if ts == 0 {
		return 0
	}
	s := int64(ts)
	q, r := t/s, t%s
	if q > math.MaxInt64/int64(time.Second)-1 {
		return math.MaxInt64
	}
	if q < math.MinInt64/int64(time.Second)+1 {
		return math.MinInt64
	}
	return time.Duration(q*int64(time.Second) + r*int64(time.Second)/s)
}
