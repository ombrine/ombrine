// Package webm demuxes Matroska and WebM: progressive files (Open, a
// media.Demuxer over a media.Source) and the MSE WebM byte stream format
// (NewSegmentParser, a media.SegmentParser).
//
// Supported: EBML header checks (DocType webm/matroska, DocTypeReadVersion
// <= 4), Segments of known and unknown size, SeekHead, Info, Tracks
// (VP8, VP9, AV1, H.264, HEVC, Opus, Vorbis, AAC, FLAC, MP3, PCM, WebVTT),
// header-stripping and zlib ContentEncodings (encrypted tracks are marked
// media.Track.Encrypted and passed through), Cues, Clusters of known and
// unknown size, SimpleBlock and BlockGroup with Xiph, EBML and fixed-size
// lacing, BlockDuration/DefaultDuration, ReferenceBlock and
// DiscardPadding. Tags, Chapters and Attachments are skipped.
//
// Track.Config is normalised per media/README.md: nil for VP8/VP9, the
// av1C record for AV1, avcC/hvcC, the AudioSpecificConfig for AAC (built
// from the codec id when CodecPrivate is missing), OpusHead, the Vorbis
// Xiph-laced headers, the 34-byte FLAC STREAMINFO and the pcm.Format
// record for PCM.
//
// Everything is hostile input: element sizes are checked against their
// parent, the source size and fixed caps before any allocation, master
// elements are parsed by fixed-depth code (no generic recursion), lacing
// is validated, and the incremental parser buffers at most one element.
package webm

import (
	"browser/media"
)

func init() {
	media.RegisterContainer(&media.ContainerFormat{
		Name: "webm",
		// Chromium plays video/x-matroska and audio/x-matroska from
		// <video src> (canPlayType "maybe") but not through MSE; whether
		// a MIME type is an MSE byte stream is decided by media/support.
		MIMETypes: []string{"video/webm", "audio/webm", "video/x-matroska", "audio/x-matroska"},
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

// Sniff reports whether head starts an EBML header whose DocType is webm
// or matroska.
func Sniff(head []byte) bool {
	id, size, n, err := readHeaderBytes(head, 8)
	if err != nil || n == 0 || id != idEBML || size == unknownSize || size > maxEBMLHeaderSize {
		return false
	}
	b := head[n:]
	if int64(len(b)) > size {
		b = b[:size]
	}
	it := elemIter{b: b}
	for {
		id, d, ok := it.next()
		if !ok {
			// A header cut by the sniff window: look for the DocType
			// string itself.
			return it.err != nil && (containsDocType(b, "webm") || containsDocType(b, "matroska"))
		}
		if id == idDocType {
			s := getString(d)
			return s == "webm" || s == "matroska"
		}
	}
}

// containsDocType looks for a DocType element with value s in b.
func containsDocType(b []byte, s string) bool {
	for i := 0; i+3+len(s) <= len(b); i++ {
		if b[i] == 0x42 && b[i+1] == 0x82 && int(b[i+2]) == 0x80|len(s) && string(b[i+3:i+3+len(s)]) == s {
			return true
		}
	}
	return false
}
