// Package silk is the SILK layer of the Opus decoder (RFC 6716 section
// 4.2), a port of the libopus 1.5.2 fixed-point SILK decoder (silk/dec_API.c
// and the files it uses). The output is bit-exact with libopus.
//
// Copyright (c) 2006-2011 Skype Limited. All rights reserved.
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).
package silk

import (
	"errors"

	"browser/media/codec/audio/opus/internal/ec"
)

// Lost-flag values for Decode (FLAG_DECODE_NORMAL, FLAG_PACKET_LOST,
// FLAG_DECODE_LBRR).
const (
	DecodeNormal = 0
	PacketLost   = 1
	DecodeLBRR   = 2
)

// ErrInvalid reports an undecodable SILK frame or bad control values.
var ErrInvalid = errors.New("silk: invalid frame")

// DecControl mirrors silk_DecControlStruct.
type DecControl struct {
	ChannelsAPI        int // output channels (1 or 2)
	ChannelsInternal   int // coded channels (1 or 2)
	APISampleRate      int // output rate: 8000, 12000, 16000, 24000 or 48000
	InternalSampleRate int // 8000, 12000 or 16000
	PayloadSizeMs      int // 10, 20, 40 or 60 (0 = lost packet, 10 ms)
	PrevPitchLag       int // out: pitch lag of the previous frame (48 kHz samples)
}

// Decoder is the SILK decoder state (silk_decoder: two channel states plus
// stereo state). The zero value must be initialised with Init.
type Decoder struct {
	ch                   [2]chanState
	stereo               stereoState
	nChannelsAPI         int
	nChannelsInternal    int
	prevDecodeOnlyMiddle int

	sc     scratch
	tmp    [2][maxFrameLength + 2]int16
	resOut [maxFrameLength * 3]int16 // one channel at up to 48 kHz
}

// MaxFrameSamples is the largest number of samples per channel one Decode
// call returns (20 ms at 48 kHz).
const MaxFrameSamples = 960

// Init initialises the state (silk_InitDecoder).
func (d *Decoder) Init() {
	for n := range d.ch {
		d.ch[n].init()
	}
	d.stereo = stereoState{}
	d.prevDecodeOnlyMiddle = 0
	d.nChannelsAPI = 0
	d.nChannelsInternal = 0
}

// Reset resets the state (silk_ResetDecoder): like Init, but keeps the
// channel counts of the previous call.
func (d *Decoder) Reset() {
	for n := range d.ch {
		d.ch[n].reset()
	}
	d.stereo = stereoState{}
	d.prevDecodeOnlyMiddle = 0
}

// Decode decodes one Opus frame's worth of SILK (silk_Decode): 10 or 20 ms
// of audio per call (a 40/60 ms packet takes several calls, newPacket set
// on the first). out receives interleaved int16 at ctl.APISampleRate with
// ctl.ChannelsAPI channels and must hold at least the frame size; it
// returns the number of samples per channel written.
func (d *Decoder) Decode(ctl *DecControl, lostFlag int, newPacket bool, rd *ec.Decoder, out []int16) (int, error) {
	if ctl.ChannelsInternal != 1 && ctl.ChannelsInternal != 2 ||
		ctl.ChannelsAPI != 1 && ctl.ChannelsAPI != 2 ||
		lostFlag < DecodeNormal || lostFlag > DecodeLBRR {
		return 0, ErrInvalid
	}
	switch ctl.APISampleRate {
	case 8000, 12000, 16000, 24000, 48000:
	default:
		return 0, ErrInvalid
	}
	ch := &d.ch
	decodeOnlyMiddle := 0
	var msPredQ13 [2]int32

	if newPacket {
		for n := 0; n < ctl.ChannelsInternal; n++ {
			ch[n].nFramesDecoded = 0
		}
	}
	if ctl.ChannelsInternal > d.nChannelsInternal {
		ch[1].init()
	}
	stereoToMono := ctl.ChannelsInternal == 1 && d.nChannelsInternal == 2 &&
		ctl.InternalSampleRate == 1000*ch[0].fsKHz

	if ch[0].nFramesDecoded == 0 {
		for n := 0; n < ctl.ChannelsInternal; n++ {
			switch ctl.PayloadSizeMs {
			case 0, 10:
				ch[n].nFramesPerPacket = 1
				ch[n].nbSubfr = 2
			case 20:
				ch[n].nFramesPerPacket = 1
				ch[n].nbSubfr = 4
			case 40:
				ch[n].nFramesPerPacket = 2
				ch[n].nbSubfr = 4
			case 60:
				ch[n].nFramesPerPacket = 3
				ch[n].nbSubfr = 4
			default:
				return 0, ErrInvalid
			}
			fsKHzDec := (ctl.InternalSampleRate >> 10) + 1
			if fsKHzDec != 8 && fsKHzDec != 12 && fsKHzDec != 16 {
				return 0, ErrInvalid
			}
			if err := ch[n].setFs(fsKHzDec, ctl.APISampleRate); err != nil {
				return 0, ErrInvalid
			}
		}
	}
	// Defensive: the Opus layer never calls more often than the packet
	// has frames, and a channel must be configured before use.
	// Concealment may run more calls than the packet had frames (it
	// never indexes the per-frame flags).
	for n := 0; n < ctl.ChannelsInternal; n++ {
		if ch[n].fsKHz == 0 || ch[n].frameLength != ch[0].frameLength {
			return 0, ErrInvalid
		}
		if lostFlag != PacketLost && (ch[n].nFramesDecoded >= ch[n].nFramesPerPacket || ch[n].nFramesDecoded >= maxFramesPerPacket) {
			return 0, ErrInvalid
		}
	}

	if ctl.ChannelsAPI == 2 && ctl.ChannelsInternal == 2 && (d.nChannelsAPI == 1 || d.nChannelsInternal == 1) {
		d.stereo.predPrevQ13 = [2]int32{}
		d.stereo.sSide = [2]int16{}
		ch[1].resampler = ch[0].resampler
	}
	d.nChannelsAPI = ctl.ChannelsAPI
	d.nChannelsInternal = ctl.ChannelsInternal

	if lostFlag != PacketLost && ch[0].nFramesDecoded == 0 {
		// First call for this payload: VAD and LBRR flags.
		for n := 0; n < ctl.ChannelsInternal; n++ {
			for i := 0; i < ch[n].nFramesPerPacket; i++ {
				ch[n].vadFlags[i] = b2i(rd.BitLogp(1))
			}
			ch[n].lbrrFlag = b2i(rd.BitLogp(1))
		}
		for n := 0; n < ctl.ChannelsInternal; n++ {
			ch[n].lbrrFlags = [maxFramesPerPacket]int{}
			if ch[n].lbrrFlag != 0 {
				if ch[n].nFramesPerPacket == 1 {
					ch[n].lbrrFlags[0] = 1
				} else {
					sym := rd.ICDF(lbrrFlagsICDFPtr[ch[n].nFramesPerPacket-2], 8) + 1
					for i := 0; i < ch[n].nFramesPerPacket; i++ {
						ch[n].lbrrFlags[i] = (sym >> uint(i)) & 1
					}
				}
			}
		}
		if lostFlag == DecodeNormal {
			// Skip all LBRR data.
			for i := 0; i < ch[0].nFramesPerPacket; i++ {
				for n := 0; n < ctl.ChannelsInternal; n++ {
					if ch[n].lbrrFlags[i] != 0 {
						if ctl.ChannelsInternal == 2 && n == 0 {
							stereoDecodePred(rd, &msPredQ13)
							if ch[1].lbrrFlags[i] == 0 {
								decodeOnlyMiddle = stereoDecodeMidOnly(rd)
							}
						}
						condCoding := codeIndependently
						if i > 0 && ch[n].lbrrFlags[i-1] != 0 {
							condCoding = codeConditionally
						}
						ch[n].decodeIndices(rd, i, true, condCoding)
						decodePulses(rd, d.sc.pulses[:], int(ch[n].indices.signalType),
							int(ch[n].indices.quantOffsetType), ch[n].frameLength)
					}
				}
			}
		}
	}

	if ctl.ChannelsInternal == 2 {
		fd := ch[0].nFramesDecoded
		if lostFlag == DecodeNormal || (lostFlag == DecodeLBRR && ch[0].lbrrFlags[fd] == 1) {
			stereoDecodePred(rd, &msPredQ13)
			if (lostFlag == DecodeNormal && ch[1].vadFlags[fd] == 0) ||
				(lostFlag == DecodeLBRR && ch[1].lbrrFlags[fd] == 0) {
				decodeOnlyMiddle = stereoDecodeMidOnly(rd)
			} else {
				decodeOnlyMiddle = 0
			}
		} else {
			msPredQ13[0] = int32(int16(d.stereo.predPrevQ13[0]))
			msPredQ13[1] = int32(int16(d.stereo.predPrevQ13[1]))
		}
	}

	if ctl.ChannelsInternal == 2 && decodeOnlyMiddle == 0 && d.prevDecodeOnlyMiddle == 1 {
		c1 := &ch[1]
		c1.outBuf = [len(c1.outBuf)]int16{}
		c1.sLPCQ14Buf = [maxLPCOrder]int32{}
		c1.lagPrev = 100
		c1.lastGainIndex = 10
		c1.prevSignalType = typeNoVoiceActivity
		c1.firstFrameAfterReset = true
	}

	var hasSide bool
	if lostFlag == DecodeNormal {
		hasSide = decodeOnlyMiddle == 0
	} else {
		hasSide = d.prevDecodeOnlyMiddle == 0 ||
			(ctl.ChannelsInternal == 2 && lostFlag == DecodeLBRR && ch[1].lbrrFlags[ch[1].nFramesDecoded] == 1)
	}

	nSamplesOutDec := 0
	for n := 0; n < ctl.ChannelsInternal; n++ {
		if n == 0 || hasSide {
			frameIndex := ch[0].nFramesDecoded - n
			var condCoding int
			switch {
			case frameIndex <= 0:
				condCoding = codeIndependently
			case lostFlag == DecodeLBRR:
				if ch[n].lbrrFlags[frameIndex-1] != 0 {
					condCoding = codeConditionally
				} else {
					condCoding = codeIndependently
				}
			case n > 0 && d.prevDecodeOnlyMiddle != 0:
				condCoding = codeIndepNoLTPScale
			default:
				condCoding = codeConditionally
			}
			nSamplesOutDec = ch[n].decodeFrame(rd, d.tmp[n][2:], lostFlag, condCoding, &d.sc)
		} else {
			clear(d.tmp[n][2 : 2+nSamplesOutDec])
		}
		ch[n].nFramesDecoded++
	}

	if ctl.ChannelsAPI == 2 && ctl.ChannelsInternal == 2 {
		d.stereo.msToLR(d.tmp[0][:], d.tmp[1][:], &msPredQ13, ch[0].fsKHz, nSamplesOutDec)
	} else {
		d.tmp[0][0], d.tmp[0][1] = d.stereo.sMid[0], d.stereo.sMid[1]
		d.stereo.sMid[0], d.stereo.sMid[1] = d.tmp[0][nSamplesOutDec], d.tmp[0][nSamplesOutDec+1]
	}

	nSamplesOut := nSamplesOutDec * ctl.APISampleRate / (ch[0].fsKHz * 1000)
	if len(out) < nSamplesOut*ctl.ChannelsAPI || nSamplesOut > len(d.resOut) {
		return 0, ErrInvalid
	}
	res := d.resOut[:nSamplesOut]
	for n := 0; n < min(ctl.ChannelsAPI, ctl.ChannelsInternal); n++ {
		if ctl.ChannelsAPI == 2 {
			ch[n].resampler.resample(res, d.tmp[n][1:1+nSamplesOutDec])
			for i := 0; i < nSamplesOut; i++ {
				out[n+2*i] = res[i]
			}
		} else {
			ch[n].resampler.resample(out[:nSamplesOut], d.tmp[n][1:1+nSamplesOutDec])
		}
	}
	if ctl.ChannelsAPI == 2 && ctl.ChannelsInternal == 1 {
		if stereoToMono {
			ch[1].resampler.resample(res, d.tmp[0][1:1+nSamplesOutDec])
			for i := 0; i < nSamplesOut; i++ {
				out[1+2*i] = res[i]
			}
		} else {
			for i := 0; i < nSamplesOut; i++ {
				out[1+2*i] = out[2*i]
			}
		}
	}

	if ch[0].prevSignalType == typeVoiced {
		multTab := [3]int{6, 4, 3}
		ctl.PrevPitchLag = ch[0].lagPrev * multTab[(ch[0].fsKHz-8)>>2]
	} else {
		ctl.PrevPitchLag = 0
	}
	if lostFlag == PacketLost {
		for i := 0; i < d.nChannelsInternal; i++ {
			ch[i].lastGainIndex = 10
		}
	} else {
		d.prevDecodeOnlyMiddle = decodeOnlyMiddle
	}
	return nSamplesOut, nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
