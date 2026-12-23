package opus

// MultistreamDecoder decodes an Opus multistream packet (RFC 7845 section
// 5.1.1, libopus opus_multistream_decoder.c): one or more elementary
// streams, the first Coupled of them stereo, routed to output channels by
// a mapping table. Output channels are in mapping-table order. Streams
// that feed no output channel are skipped (only their framing is parsed),
// so a header cannot make the decoder allocate or decode more than one
// stream per output channel.
type MultistreamDecoder struct {
	fs       int
	channels int
	streams  []*StreamDecoder
	coupled  int
	mapping  []byte
	buf      []float32
	skip     packet // framing of skipped streams
	// lastDuration is the duration of the last decoded packet.
	lastDuration int
}

// NewMultistreamDecoder returns a multistream decoder at fs Hz for
// channels output channels (1..255; the audio pipeline caps at 8).
// mapping[i] is the coded channel feeding output i (coupled streams
// provide channels 2s and 2s+1, mono streams coupled+s) or 255 for
// silence.
func NewMultistreamDecoder(fs, channels, streams, coupled int, mapping []byte) (*MultistreamDecoder, error) {
	if channels < 1 || channels > 255 || streams < 1 || coupled < 0 || coupled > streams ||
		streams+coupled > 255 || len(mapping) != channels {
		return nil, ErrBadArg
	}
	for _, m := range mapping {
		if m != 255 && int(m) >= streams+coupled {
			return nil, ErrBadArg
		}
	}
	d := &MultistreamDecoder{fs: fs, channels: channels, coupled: coupled, mapping: append([]byte(nil), mapping...)}
	d.streams = make([]*StreamDecoder, streams)
	for _, m := range mapping {
		if m == 255 {
			continue
		}
		s, ch := int(m)-coupled, 1
		if int(m) < 2*coupled {
			s, ch = int(m)/2, 2
		}
		if d.streams[s] != nil {
			continue
		}
		sd, err := NewStreamDecoder(fs, ch)
		if err != nil {
			return nil, err
		}
		d.streams[s] = sd
	}
	d.buf = make([]float32, 2*(fs/25*3))
	return d, nil
}

// Channels returns the output channel count.
func (d *MultistreamDecoder) Channels() int { return d.channels }

// SampleRate returns the output rate.
func (d *MultistreamDecoder) SampleRate() int { return d.fs }

// SetGain sets the output gain in Q8 dB on every stream.
func (d *MultistreamDecoder) SetGain(q8 int) {
	for _, s := range d.streams {
		if s != nil {
			s.SetGain(q8)
		}
	}
}

// Reset clears the state of every stream.
func (d *MultistreamDecoder) Reset() {
	for _, s := range d.streams {
		if s != nil {
			s.Reset()
		}
	}
	d.lastDuration = 0
}

// LastPacketDuration returns the duration of the last decoded packet.
func (d *MultistreamDecoder) LastPacketDuration() int { return d.lastDuration }

// FinalRange returns the XOR of the decoded streams' final ranges.
func (d *MultistreamDecoder) FinalRange() uint32 {
	var r uint32
	for _, s := range d.streams {
		if s != nil {
			r ^= s.FinalRange()
		}
	}
	return r
}

// validate checks the multistream packet framing and returns its
// duration in samples (opus_multistream_packet_validate).
func (d *MultistreamDecoder) validate(data []byte) (int, error) {
	var p packet
	samples := 0
	n := len(d.streams)
	for s := 0; s < n; s++ {
		if len(data) <= 0 {
			return 0, ErrInvalidPacket
		}
		if err := parsePacket(data, s != n-1, &p); err != nil {
			return 0, err
		}
		t, err := PacketSamples(data[:p.selfLen], d.fs)
		if err != nil {
			return 0, err
		}
		if s != 0 && t != samples {
			return 0, ErrInvalidPacket
		}
		samples = t
		data = data[p.selfLen:]
	}
	return samples, nil
}

// Decode decodes one multistream packet into pcm (interleaved float32)
// and returns the samples per channel; data == nil conceals frameSize
// samples (opus_multistream_decode_float).
func (d *MultistreamDecoder) Decode(data []byte, pcm []float32, frameSize int, fec bool) (int, error) {
	if frameSize <= 0 || len(pcm) < frameSize*d.channels {
		return 0, ErrBadArg
	}
	frameSize = min(frameSize, d.fs/25*3)
	plc := len(data) == 0
	if !plc {
		if len(data) < 2*len(d.streams)-1 {
			return 0, ErrInvalidPacket
		}
		n, err := d.validate(data)
		if err != nil {
			return 0, err
		}
		if n > frameSize {
			return 0, ErrBufferTooSmall
		}
		if !fec {
			// Every stream decodes n samples (also when all are skipped).
			frameSize = n
		}
	}
	for s, sd := range d.streams {
		if !plc && len(data) <= 0 {
			return 0, ErrInternal
		}
		if sd == nil {
			// Unreferenced stream: skip its bytes.
			if !plc {
				if err := parsePacket(data, s != len(d.streams)-1, &d.skip); err != nil {
					return 0, err
				}
				data = data[d.skip.selfLen:]
			}
			continue
		}
		used := 0
		ret, err := sd.decodeNative(data, d.buf, frameSize, fec, s != len(d.streams)-1, &used)
		if err != nil {
			return 0, err
		}
		if !plc {
			data = data[used:]
		}
		if ret <= 0 {
			return 0, ErrInternal
		}
		frameSize = ret
		d.copyOut(pcm, s, frameSize)
	}
	for c, m := range d.mapping {
		if m == 255 {
			for i := 0; i < frameSize; i++ {
				pcm[i*d.channels+c] = 0
			}
		}
	}
	d.lastDuration = frameSize
	return frameSize, nil
}

// copyOut routes stream s's decoded audio in d.buf to its output channels.
func (d *MultistreamDecoder) copyOut(pcm []float32, s, n int) {
	nch := d.channels
	for c, m := range d.mapping {
		if m == 255 {
			continue
		}
		var off, stride int
		switch {
		case int(m) < 2*d.coupled:
			if int(m)/2 != s {
				continue
			}
			off, stride = int(m)&1, 2
		default:
			if int(m)-d.coupled != s || s < d.coupled {
				continue
			}
			off, stride = 0, 1
		}
		src := d.buf[off:]
		for i := 0; i < n; i++ {
			pcm[i*nch+c] = src[i*stride]
		}
	}
}
