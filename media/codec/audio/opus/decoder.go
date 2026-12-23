package opus

import (
	"math"

	"browser/media/codec/audio/opus/internal/celt"
	"browser/media/codec/audio/opus/internal/ec"
	"browser/media/codec/audio/opus/internal/silk"
)

// StreamDecoder decodes one elementary Opus stream (one or two coded
// channels) to float32 PCM: a port of libopus src/opus_decoder.c (float
// build, soft clipping off). Not safe for concurrent use.
type StreamDecoder struct {
	fs       int
	channels int
	silk     silk.Decoder
	silkCtl  silk.DecControl
	celt     *celt.Decoder
	gain     int // decode gain, Q8 dB

	// Reset on Reset.
	streamChannels     int
	bandwidth          int
	mode               int
	prevMode           int
	frameSize          int
	prevRedundancy     bool
	lastPacketDuration int
	rangeFinal         uint32

	rd         ec.Decoder
	pkt        packet
	pcmSilk    []int16
	transition []float32
	redundant  []float32
	window     []float32
}

// NewStreamDecoder returns a decoder producing fs Hz (8000, 12000, 16000,
// 24000 or 48000) output with 1 or 2 channels (opus_decoder_create).
func NewStreamDecoder(fs, channels int) (*StreamDecoder, error) {
	switch fs {
	case 8000, 12000, 16000, 24000, 48000:
	default:
		return nil, ErrBadArg
	}
	if channels != 1 && channels != 2 {
		return nil, ErrBadArg
	}
	c, err := celt.New(fs, channels)
	if err != nil {
		return nil, ErrBadArg
	}
	d := &StreamDecoder{fs: fs, channels: channels, celt: c}
	d.silk.Init()
	d.silkCtl.APISampleRate = fs
	d.silkCtl.ChannelsAPI = channels
	f20 := fs / 50
	d.pcmSilk = make([]int16, f20*3*channels) // up to 60 ms per SILK call chain
	d.transition = make([]float32, fs/200*channels)
	d.redundant = make([]float32, fs/200*channels)
	d.window = celt.Window()
	d.resetState()
	return d, nil
}

func (d *StreamDecoder) resetState() {
	d.streamChannels = d.channels
	d.bandwidth = 0
	d.mode = 0
	d.prevMode = 0
	d.frameSize = d.fs / 400
	d.prevRedundancy = false
	d.lastPacketDuration = 0
	d.rangeFinal = 0
}

// Reset clears the decoding state (OPUS_RESET_STATE).
func (d *StreamDecoder) Reset() {
	d.resetState()
	d.celt.Reset()
	d.silk.Reset()
}

// SampleRate returns the output rate.
func (d *StreamDecoder) SampleRate() int { return d.fs }

// Channels returns the output channel count.
func (d *StreamDecoder) Channels() int { return d.channels }

// SetGain sets the output gain in Q8 dB (OPUS_SET_GAIN, OpusHead output
// gain), clamped to [-32768, 32767].
func (d *StreamDecoder) SetGain(q8 int) {
	d.gain = max(-32768, min(32767, q8))
}

// FinalRange returns the range coder state after the last decoded packet
// (OPUS_GET_FINAL_RANGE), for conformance testing.
func (d *StreamDecoder) FinalRange() uint32 { return d.rangeFinal }

// LastPacketDuration returns the samples per channel of the last decoded
// packet or concealment (OPUS_GET_LAST_PACKET_DURATION).
func (d *StreamDecoder) LastPacketDuration() int { return d.lastPacketDuration }

// Bandwidth returns the bandwidth of the last decoded packet (0 before
// the first one).
func (d *StreamDecoder) Bandwidth() int { return d.bandwidth }

// celtSilence is the CELT silence frame decoded to fade out the CELT MDCT
// on hybrid -> SILK transitions (read only).
var celtSilence = [2]byte{0xff, 0xff}

// smoothFade cross-fades in1 into in2 over overlap samples with the
// squared CELT window.
func smoothFade(in1, in2, out []float32, overlap, channels int, window []float32, fs int) {
	inc := 48000 / fs
	if len(window) < overlap*inc || len(in1) < overlap*channels || len(in2) < overlap*channels || len(out) < overlap*channels {
		return // unreachable: the CELT window covers 2.5 ms at 48 kHz
	}
	for c := 0; c < channels; c++ {
		for i := 0; i < overlap; i++ {
			w := window[i*inc] * window[i*inc]
			out[i*channels+c] = w*in2[i*channels+c] + (1-w)*in1[i*channels+c]
		}
	}
}

// decodeFrame is opus_decode_frame. data == nil runs the PLC.
func (d *StreamDecoder) decodeFrame(data []byte, pcm []float32, frameSize int, fec bool) (int, error) {
	f20 := d.fs / 50
	f10 := f20 >> 1
	f5 := f10 >> 1
	f25 := f5 >> 1
	if frameSize < f25 {
		return 0, ErrBufferTooSmall
	}
	frameSize = min(frameSize, d.fs/25*3)
	if len(data) <= 1 {
		data = nil
		frameSize = min(frameSize, d.frameSize)
	}
	var audiosize, mode, bandwidth int
	length := len(data)
	rd := &d.rd
	if data != nil {
		audiosize = d.frameSize
		mode = d.mode
		bandwidth = d.bandwidth
		rd.Init(data)
	} else {
		audiosize = frameSize
		if d.prevRedundancy {
			mode = modeCELT
		} else {
			mode = d.prevMode
		}
		bandwidth = 0
		if mode == 0 {
			clear(pcm[:audiosize*d.channels])
			return audiosize, nil
		}
		if audiosize > f20 {
			for audiosize > 0 {
				n, err := d.decodeFrame(nil, pcm, min(audiosize, f20), false)
				if err != nil {
					return 0, err
				}
				if n <= 0 {
					return 0, ErrInternal
				}
				pcm = pcm[n*d.channels:]
				audiosize -= n
			}
			return frameSize, nil
		} else if audiosize < f20 {
			if audiosize > f10 {
				audiosize = f10
			} else if mode != modeSILK && audiosize > f5 && audiosize < f10 {
				audiosize = f5
			}
		}
	}
	if len(pcm) < audiosize*d.channels {
		return 0, ErrBufferTooSmall
	}

	transition := false
	var pcmTransition []float32
	if data != nil && d.prevMode > 0 &&
		((mode == modeCELT && d.prevMode != modeCELT && !d.prevRedundancy) ||
			(mode != modeCELT && d.prevMode == modeCELT)) {
		transition = true
	}
	if transition && mode == modeCELT {
		pcmTransition = d.transition
		if _, err := d.decodeFrame(nil, pcmTransition, min(f5, audiosize), false); err != nil {
			return 0, err
		}
	}
	if audiosize > frameSize {
		return 0, ErrBadArg
	}
	frameSize = audiosize

	// SILK.
	if mode != modeCELT {
		pcmSilk := d.pcmSilk
		if d.prevMode == modeCELT {
			d.silk.Reset()
		}
		d.silkCtl.PayloadSizeMs = max(10, 1000*audiosize/d.fs)
		if data != nil {
			d.silkCtl.ChannelsInternal = d.streamChannels
			if mode == modeSILK {
				switch bandwidth {
				case BandwidthNarrow:
					d.silkCtl.InternalSampleRate = 8000
				case BandwidthMedium:
					d.silkCtl.InternalSampleRate = 12000
				default:
					d.silkCtl.InternalSampleRate = 16000
				}
			} else {
				d.silkCtl.InternalSampleRate = 16000
			}
		}
		lostFlag := silk.DecodeNormal
		if data == nil {
			lostFlag = silk.PacketLost
		} else if fec {
			lostFlag = silk.DecodeLBRR
		}
		decoded := 0
		for decoded < frameSize {
			out := pcmSilk[decoded*d.channels:]
			n, err := d.silk.Decode(&d.silkCtl, lostFlag, decoded == 0, rd, out)
			if err != nil {
				if lostFlag != silk.DecodeNormal {
					n = frameSize
					clear(out[:min(len(out), frameSize*d.channels)])
				} else {
					return 0, ErrInvalidPacket
				}
			}
			if n <= 0 {
				return 0, ErrInternal
			}
			decoded += n
			if decoded*d.channels > len(pcmSilk) {
				return 0, ErrInternal
			}
		}
	}

	startBand := 0
	redundancy := false
	celtToSilk := false
	redundancyBytes := 0
	if !fec && mode != modeCELT && data != nil {
		hy := 0
		if mode == modeHybrid {
			hy = 20
		}
		if rd.Tell()+17+hy <= 8*length {
			if mode == modeHybrid {
				redundancy = rd.BitLogp(12)
			} else {
				redundancy = true
			}
			if redundancy {
				celtToSilk = rd.BitLogp(1)
				if mode == modeHybrid {
					redundancyBytes = int(rd.Uint(256)) + 2
				} else {
					redundancyBytes = length - ((rd.Tell() + 7) >> 3)
				}
				length -= redundancyBytes
				if length*8 < rd.Tell() || length < 0 || redundancyBytes < 0 {
					length = 0
					redundancyBytes = 0
					redundancy = false
				}
				rd.SetStorage(rd.Storage() - uint32(redundancyBytes))
			}
		}
	}
	if mode != modeCELT {
		startBand = 17
	}
	if redundancy {
		transition = false
	}
	if transition && mode != modeCELT {
		pcmTransition = d.transition
		if _, err := d.decodeFrame(nil, pcmTransition, min(f5, audiosize), false); err != nil {
			return 0, err
		}
	}
	if bandwidth != 0 {
		endBand := 21
		switch bandwidth {
		case BandwidthNarrow:
			endBand = 13
		case BandwidthMedium, BandwidthWide:
			endBand = 17
		case BandwidthSuperWide:
			endBand = 19
		}
		d.celt.SetEndBand(endBand)
	}
	d.celt.SetStreamChannels(d.streamChannels)

	var redundantRng uint32
	redundant := d.redundant
	if redundancy && celtToSilk {
		d.celt.SetStartBand(0)
		d.celt.Decode(data[length:length+redundancyBytes], nil, redundant, f5, false)
		redundantRng = d.celt.FinalRange()
	}
	d.celt.SetStartBand(startBand)

	var celtErr error
	if mode != modeSILK {
		celtFrame := min(f20, frameSize)
		if mode != d.prevMode && d.prevMode > 0 && !d.prevRedundancy {
			d.celt.Reset()
		}
		var cd []byte
		if !fec && data != nil {
			cd = data[:length]
		}
		_, celtErr = d.celt.Decode(cd, rd, pcm, celtFrame, false)
	} else {
		clear(pcm[:frameSize*d.channels])
		if d.prevMode == modeHybrid && !(redundancy && celtToSilk && d.prevRedundancy) {
			d.celt.SetStartBand(0)
			d.celt.Decode(celtSilence[:], nil, pcm, f25, false)
		}
	}

	if mode != modeCELT {
		for i := range pcm[:frameSize*d.channels] {
			pcm[i] += (1.0 / 32768.0) * float32(d.pcmSilk[i])
		}
	}
	window := d.window

	if redundancy && !celtToSilk {
		d.celt.Reset()
		d.celt.SetStartBand(0)
		d.celt.Decode(data[length:length+redundancyBytes], nil, redundant, f5, false)
		redundantRng = d.celt.FinalRange()
		o := d.channels * (frameSize - f25)
		smoothFade(pcm[o:], redundant[d.channels*f25:], pcm[o:], f25, d.channels, window, d.fs)
	}
	if redundancy && celtToSilk && (d.prevMode != modeSILK || d.prevRedundancy) {
		copy(pcm[:d.channels*f25], redundant[:d.channels*f25])
		o := d.channels * f25
		smoothFade(redundant[o:], pcm[o:], pcm[o:], f25, d.channels, window, d.fs)
	}
	if transition {
		if audiosize >= f5 {
			copy(pcm[:d.channels*f25], pcmTransition[:d.channels*f25])
			o := d.channels * f25
			smoothFade(pcmTransition[o:], pcm[o:], pcm[o:], f25, d.channels, window, d.fs)
		} else {
			smoothFade(pcmTransition, pcm, pcm, f25, d.channels, window, d.fs)
		}
	}

	if d.gain != 0 {
		g := float32(math.Exp2(float64(float32(6.48814081e-4) * float32(d.gain))))
		for i := range pcm[:frameSize*d.channels] {
			pcm[i] *= g
		}
	}

	if length <= 1 {
		d.rangeFinal = 0
	} else {
		d.rangeFinal = rd.Rng() ^ redundantRng
	}
	d.prevMode = mode
	d.prevRedundancy = redundancy && !celtToSilk
	if celtErr != nil {
		return 0, ErrInvalidPacket
	}
	return audiosize, nil
}

// Decode decodes one packet into pcm (interleaved float32, nominal
// [-1, 1]) and returns the samples per channel (opus_decode_float).
// frameSize is the capacity of pcm in samples per channel; data == nil (or
// empty) conceals a lost packet of frameSize samples (a multiple of 2.5
// ms). With fec, the packet's in-band FEC (LBRR) data is decoded to
// reconstruct the previous, lost packet.
func (d *StreamDecoder) Decode(data []byte, pcm []float32, frameSize int, fec bool) (int, error) {
	if frameSize <= 0 || len(pcm) < frameSize*d.channels {
		return 0, ErrBadArg
	}
	if len(data) > 0 && !fec {
		n, err := PacketSamples(data, d.fs)
		if err != nil || n <= 0 {
			return 0, ErrInvalidPacket
		}
		frameSize = min(frameSize, n)
	}
	return d.decodeNative(data, pcm, frameSize, fec, false, nil)
}

// decodeNative is opus_decode_native. With selfDelimited, the packet is
// parsed as a self-delimited packet and *used receives its length.
func (d *StreamDecoder) decodeNative(data []byte, pcm []float32, frameSize int, fec, selfDelimited bool, used *int) (int, error) {
	if (fec || len(data) == 0) && frameSize%(d.fs/400) != 0 {
		return 0, ErrBadArg
	}
	if len(data) == 0 {
		count := 0
		for count < frameSize {
			n, err := d.decodeFrame(nil, pcm[count*d.channels:], frameSize-count, false)
			if err != nil {
				return 0, err
			}
			if n <= 0 {
				return 0, ErrInternal
			}
			count += n
		}
		d.lastPacketDuration = count
		return count, nil
	}
	pMode := packetMode(data[0])
	pBandwidth := PacketBandwidth(data[0])
	pFrameSize := SamplesPerFrame(data[0], d.fs)
	pChannels := PacketChannels(data[0])
	p := &d.pkt
	if err := parsePacket(data, selfDelimited, p); err != nil {
		return 0, err
	}
	if used != nil {
		*used = p.selfLen
	}
	if fec {
		if frameSize < pFrameSize || pMode == modeCELT || d.mode == modeCELT {
			return d.decodeNative(nil, pcm, frameSize, false, false, nil)
		}
		durationCopy := d.lastPacketDuration
		if frameSize-pFrameSize != 0 {
			if _, err := d.decodeNative(nil, pcm, frameSize-pFrameSize, false, false, nil); err != nil {
				d.lastPacketDuration = durationCopy
				return 0, err
			}
		}
		d.mode = pMode
		d.bandwidth = pBandwidth
		d.frameSize = pFrameSize
		d.streamChannels = pChannels
		if _, err := d.decodeFrame(p.frames[0], pcm[d.channels*(frameSize-pFrameSize):], pFrameSize, true); err != nil {
			return 0, err
		}
		d.lastPacketDuration = frameSize
		return frameSize, nil
	}
	if p.count*pFrameSize > frameSize {
		return 0, ErrBufferTooSmall
	}
	d.mode = pMode
	d.bandwidth = pBandwidth
	d.frameSize = pFrameSize
	d.streamChannels = pChannels
	nb := 0
	for i := 0; i < p.count; i++ {
		n, err := d.decodeFrame(p.frames[i], pcm[nb*d.channels:], frameSize-nb, false)
		if err != nil {
			return 0, err
		}
		nb += n
	}
	d.lastPacketDuration = nb
	return nb, nil
}
