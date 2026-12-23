// Package wav demuxes RIFF/WAVE, RF64 and BW64 files carrying PCM, IEEE
// float, A-law or mu-law audio (WAVE_FORMAT_EXTENSIBLE included). The
// track's Config is the media/codec/audio/pcm Format record.
//
// Files are hostile input: chunk walking is bounded, sizes are checked
// against the source, and samples are cut into small fixed-size blocks.
// Streams with an unknown data size (0 or 0xFFFFFFFF, as written by live
// encoders) play until the end of the source.
package wav

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"time"

	"browser/media"
	"browser/media/codec/audio"
	"browser/media/codec/audio/pcm"
)

func init() {
	media.RegisterContainer(&media.ContainerFormat{
		Name:      "wav",
		MIMETypes: []string{"audio/wav", "audio/wave", "audio/x-wav", "audio/vnd.wave", "audio/x-pn-wav"},
		Sniff:     Sniff,
		Open:      func(src media.Source) (media.Demuxer, error) { return Open(src) },
	})
}

// Sniff reports whether head starts a RIFF/RF64/BW64 WAVE file.
func Sniff(head []byte) bool {
	if len(head) < 12 || string(head[8:12]) != "WAVE" {
		return false
	}
	switch string(head[:4]) {
	case "RIFF", "RF64", "BW64":
		return true
	}
	return false
}

const (
	maxChunksBeforeData = 4096
	maxHeaderScan       = 64 << 20 // header chunks must end within the first 64 MiB
	maxPacketBytes      = 64 << 10
)

// WAVE format tags.
const (
	tagPCM        = 0x0001
	tagIEEEFloat  = 0x0003
	tagALaw       = 0x0006
	tagMuLaw      = 0x0007
	tagExtensible = 0xFFFE
)

// Demuxer reads one WAV file. It implements media.Demuxer.
type Demuxer struct {
	src        media.Source
	track      media.Track
	blockAlign int
	rate       int
	dataStart  int64
	dataSize   int64 // -1 = unknown (until end of source)
	frame      int64 // next frame to read
	pktFrames  int
	eof        bool
}

var errNotWAV = errors.New("wav: not a WAVE file")

// Open parses the header of a WAV file. It returns media.ErrNeedMore while
// the header has not been received yet.
func Open(src media.Source) (*Demuxer, error) {
	var hdr [12]byte
	if err := readFull(src, 0, hdr[:]); err != nil {
		return nil, err
	}
	if !Sniff(hdr[:]) {
		return nil, errNotWAV
	}
	rf64 := string(hdr[:4]) != "RIFF"
	d := &Demuxer{src: src, dataSize: -1}
	var (
		haveFmt  bool
		ds64Data int64 = -1
		f        pcm.Format
		bits     int
		chunkHdr [8]byte
		off      int64 = 12
	)
	for i := 0; ; i++ {
		if i >= maxChunksBeforeData || off > maxHeaderScan {
			return nil, errors.Join(media.ErrTooLarge, errors.New("wav: no data chunk"))
		}
		if err := readFull(src, off, chunkHdr[:]); err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				return nil, errors.Join(media.ErrInvalid, errors.New("wav: no data chunk"))
			}
			return nil, err
		}
		id := string(chunkHdr[:4])
		size := int64(binary.LittleEndian.Uint32(chunkHdr[4:]))
		body := off + 8
		switch id {
		case "ds64":
			if size < 24 {
				return nil, errors.Join(media.ErrInvalid, errors.New("wav: short ds64"))
			}
			var b [24]byte
			if err := readFull(src, body, b[:]); err != nil {
				return nil, eofInvalid(err)
			}
			v := binary.LittleEndian.Uint64(b[8:16])
			if v < 1<<62 {
				ds64Data = int64(v)
			}
		case "fmt ":
			if size < 16 || size > 4096 {
				return nil, errors.Join(media.ErrInvalid, errors.New("wav: bad fmt chunk size"))
			}
			b := make([]byte, size)
			if err := readFull(src, body, b); err != nil {
				return nil, eofInvalid(err)
			}
			var err error
			f, bits, err = parseFmt(b, d)
			if err != nil {
				return nil, err
			}
			haveFmt = true
		case "data":
			if !haveFmt {
				return nil, errors.Join(media.ErrUnsupported, errors.New("wav: data before fmt"))
			}
			d.dataStart = body
			switch {
			case rf64 && size == 0xFFFFFFFF && ds64Data >= 0:
				d.dataSize = ds64Data
			case size == 0 || size == 0xFFFFFFFF:
				d.dataSize = -1
			default:
				d.dataSize = size
			}
			goto done
		}
		off = body + size + size&1
	}
done:
	d.track = media.Track{
		ID:            1,
		Kind:          media.KindAudio,
		Codec:         media.CodecPCM,
		CodecString:   "1",
		Config:        f.Encode(),
		SampleRate:    d.rate,
		Channels:      f.Channels,
		BitsPerSample: bits,
		Default:       true,
	}
	d.pktFrames = max(1, min(max(256, d.rate/40), maxPacketBytes/d.blockAlign))
	if d.dataSize >= 0 {
		d.dataSize -= d.dataSize % int64(d.blockAlign)
		d.track.Duration = framesDur(d.dataSize/int64(d.blockAlign), d.rate)
	}
	return d, nil
}

func eofInvalid(err error) error {
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return errors.Join(media.ErrInvalid, errors.New("wav: truncated header"))
	}
	return err
}

// parseFmt decodes a fmt chunk body and fills d.rate/d.blockAlign.
func parseFmt(b []byte, d *Demuxer) (pcm.Format, int, error) {
	le := binary.LittleEndian
	tag := le.Uint16(b[0:])
	ch := int(le.Uint16(b[2:]))
	rate := int(le.Uint32(b[4:]))
	align := int(le.Uint16(b[12:]))
	bits := int(le.Uint16(b[14:]))
	var layout audio.Layout
	if tag == tagExtensible {
		if len(b) < 40 || le.Uint16(b[16:]) < 22 {
			return pcm.Format{}, 0, errors.Join(media.ErrInvalid, errors.New("wav: short WAVE_FORMAT_EXTENSIBLE"))
		}
		mask := le.Uint32(b[20:])
		// Only speaker bits we model; anything else falls back to the
		// default layout for the channel count.
		if mask&^0x7FF == 0 && audio.Layout(mask).Count() == ch {
			layout = audio.Layout(mask)
		}
		guid := b[24:40]
		if string(guid[2:]) != "\x00\x00\x00\x00\x10\x00\x80\x00\x00\xaa\x00\x38\x9b\x71" {
			return pcm.Format{}, 0, errors.Join(media.ErrUnsupported, errors.New("wav: unknown sub-format GUID"))
		}
		tag = le.Uint16(guid)
	}
	if ch <= 0 || ch > media.MaxChannels {
		return pcm.Format{}, 0, errors.Join(media.ErrUnsupported, errors.New("wav: channel count"))
	}
	if rate <= 0 || rate > media.MaxSampleRate {
		return pcm.Format{}, 0, errors.Join(media.ErrUnsupported, errors.New("wav: sample rate"))
	}
	if align <= 0 || align%ch != 0 {
		return pcm.Format{}, 0, errors.Join(media.ErrInvalid, errors.New("wav: block align"))
	}
	container := align / ch * 8 // bits per sample slot
	var enc pcm.Encoding
	switch tag {
	case tagPCM:
		// wBitsPerSample may be smaller than the slot (20-in-24, 12-in-16):
		// samples are left-justified, so the slot size decides.
		if bits > container || bits == 0 {
			bits = container
		}
		enc = pcm.IntEncoding(container, false, false)
	case tagIEEEFloat:
		enc = pcm.FloatEncoding(container, false)
		bits = container
	case tagALaw:
		if container == 8 {
			enc = pcm.ALaw
		}
		bits = 8
	case tagMuLaw:
		if container == 8 {
			enc = pcm.MuLaw
		}
		bits = 8
	}
	if enc == pcm.EncodingInvalid {
		return pcm.Format{}, 0, errors.Join(media.ErrUnsupported, errors.New("wav: unsupported format"))
	}
	if layout == 0 {
		layout = audio.DefaultLayout(ch)
	}
	d.rate, d.blockAlign = rate, align
	return pcm.Format{Encoding: enc, Channels: ch, Layout: layout}, bits, nil
}

// Tracks returns the single audio track.
func (d *Demuxer) Tracks() []media.Track { return []media.Track{d.track} }

// Duration returns the duration from the data size; for streamed files it
// is estimated from the source size once the source is complete.
func (d *Demuxer) Duration() time.Duration {
	n, complete := d.src.Size()
	if d.dataSize >= 0 && (!complete || n >= d.dataStart+d.dataSize) {
		return d.track.Duration
	}
	if complete && n > d.dataStart {
		return framesDur((n-d.dataStart)/int64(d.blockAlign), d.rate)
	}
	return 0
}

// ReadSample returns the next block of frames.
func (d *Demuxer) ReadSample() (media.Sample, error) {
	if d.eof {
		return media.Sample{}, io.EOF
	}
	ba := int64(d.blockAlign)
	off := d.dataStart + d.frame*ba
	want := int64(d.pktFrames) * ba
	if d.dataSize >= 0 {
		left := d.dataStart + d.dataSize - off
		if left <= 0 {
			d.eof = true
			return media.Sample{}, io.EOF
		}
		want = min(want, left)
	}
	buf := make([]byte, want)
	n, err := d.src.ReadAt(buf, off)
	if err != nil && n < int(want) {
		if errors.Is(err, media.ErrNeedMore) {
			return media.Sample{}, media.ErrNeedMore
		}
		if err != io.EOF && err != io.ErrUnexpectedEOF {
			return media.Sample{}, err
		}
		// End of the source: emit the whole frames we got (truncated
		// file or unknown-size stream).
		d.eof = true
		n -= n % d.blockAlign
		if n == 0 {
			return media.Sample{}, io.EOF
		}
		buf = buf[:n]
	}
	frames := int64(len(buf)) / ba
	s := media.Sample{
		Track:    d.track.ID,
		PTS:      framesDur(d.frame, d.rate),
		Duration: framesDur(d.frame+frames, d.rate) - framesDur(d.frame, d.rate),
		Key:      true,
		Data:     buf[:frames*ba],
	}
	s.DTS = s.PTS
	d.frame += frames
	return s, nil
}

// Seek positions the demuxer at the frame containing t (clamped to the
// stream).
func (d *Demuxer) Seek(t time.Duration) error {
	if t < 0 {
		t = 0
	}
	fr := samplesAt(t, d.rate)
	total := int64(-1)
	if d.dataSize >= 0 {
		total = d.dataSize / int64(d.blockAlign)
	} else if n, complete := d.src.Size(); complete {
		total = max(0, (n-d.dataStart)/int64(d.blockAlign))
	}
	if total >= 0 && fr > total {
		fr = total
	}
	d.frame = fr
	d.eof = false
	return nil
}

// samplesAt converts a time to a sample index, rounding up so that the
// (truncated) PTS of a sample maps back to that sample.
func samplesAt(t time.Duration, rate int) int64 {
	if t <= 0 || rate <= 0 {
		return 0
	}
	sec := int64(t / time.Second)
	rem := int64(t % time.Second)
	if sec > 1<<40 {
		sec = 1 << 40
	}
	return sec*int64(rate) + (rem*int64(rate)+int64(time.Second)-1)/int64(time.Second)
}

func framesDur(n int64, rate int) time.Duration {
	if rate <= 0 || n < 0 {
		return 0
	}
	sec := n / int64(rate)
	if sec >= math.MaxInt64/int64(time.Second) {
		return math.MaxInt64 // saturate (36-bit sample numbers, 1 Hz rates, RF64 sizes)
	}
	rem := n % int64(rate)
	return time.Duration(sec)*time.Second + time.Duration(rem*int64(time.Second)/int64(rate))
}

// readFull reads len(b) bytes at off. A short read at the end of a complete
// source is io.ErrUnexpectedEOF (io.EOF when nothing was read).
func readFull(src media.Source, off int64, b []byte) error {
	n, err := src.ReadAt(b, off)
	if n == len(b) {
		return nil
	}
	if err == nil {
		err = io.ErrUnexpectedEOF
	}
	if errors.Is(err, media.ErrNeedMore) {
		return media.ErrNeedMore
	}
	if err == io.EOF && n > 0 {
		return io.ErrUnexpectedEOF
	}
	return err
}
