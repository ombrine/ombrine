package aac

// HE-AAC extension payloads and the plug-in point for the spectral band
// replication (SBR, ISO/IEC 14496-3 4.6.18) and parametric stereo (PS,
// 8.6.4) tools.
//
// The tools are in sbr_*.go and ps_*.go and register through newSBRTool.
// Without a tool (newSBRTool nil, or a Decoder whose copy was cleared)
// HE-AAC (mp4a.40.5) and HE-AAC v2 (mp4a.40.29) streams play as their
// AAC-LC core, at the core sampling frequency, as decoders without SBR
// do, and the SBR payloads in fill elements are skipped.

// extension_type values of extension_payload() in a fill_element.
const (
	extFill     = 0  // EXT_FILL
	extFillData = 1  // EXT_FILL_DATA
	extDataElem = 2  // EXT_DATA_ELEMENT
	extDRC      = 11 // EXT_DYNAMIC_RANGE
	extSBR      = 13 // EXT_SBR_DATA
	extSBRCRC   = 14 // EXT_SBR_DATA_CRC
)

// maxExtPayload is the largest extension payload of one fill_element in
// bytes: count 15 plus esc_count 255, minus one.
const maxExtPayload = 15 + 255 - 1

// sbrParams describes one channel element to an SBR tool.
type sbrParams struct {
	// CoreRate is the sampling frequency of the AAC core
	// (samplingFrequency of the AudioSpecificConfig or the ADTS header).
	CoreRate int
	// OutRate is the output sampling frequency: 2*CoreRate (dual-rate
	// SBR), or CoreRate for downsampled SBR (explicit signalling with
	// extensionSamplingFrequency equal to samplingFrequency). The tool
	// always runs SBR at twice the core rate internally.
	OutRate int
	// Channels is 1 for a single_channel_element or an LFE and 2 for a
	// channel_pair_element (sbr_single_channel_element or
	// sbr_channel_pair_element in sbr_data()).
	Channels int
	// LFE marks a low frequency element: it never carries SBR data and
	// only needs resampling to OutRate.
	LFE bool
	// StereoOut is set for the single SCE of a mono stream in which PS is
	// signalled or not ruled out: the tool renders two output channels
	// (PS stereo once ps_data() has been seen, the mono SBR signal on
	// both channels before that).
	StereoOut bool
}

// sbrTool decodes the SBR (and PS) extension of one channel element. The
// decoder creates one per element of the channel layout when SBR is
// active, and calls, for every raw_data_block:
//
//   - Parse once for each EXT_SBR_DATA / EXT_SBR_DATA_CRC fill element
//     that follows the element (usually zero or one per frame), in
//     bitstream order, after the element's core has been decoded;
//   - Synthesize once, after the whole raw_data_block has been parsed.
//
// Reset is called on Flush (seeking). All slices passed in are owned by
// the decoder and only valid during the call.
type sbrTool interface {
	// Parse reads one sbr_extension_data(id_aac, bs_crc_flag). payload
	// holds the payload bits MSB first, starting with the bit that
	// follows extension_type (so bs_sbr_crc_bits come first when crc is
	// set, then bs_header_flag); bits is the payload length in bits
	// (8*cnt - 4, at most 8*maxExtPayload - 4). Bits past the
	// sbr_extension_data are fill bits. The decoder ignores the result
	// apart from tests: on error the tool keeps its own concealment
	// state (for example by repeating the last envelope or turning the
	// high band off until the next sbr_header).
	Parse(payload []byte, bits int, crc bool) error
	// Synthesize produces this frame's output from the core output.
	// core[0] (and core[1] for a channel pair) hold the frameLength
	// (1024) time samples of the AAC core for the frame, scaled so that
	// full scale is +-32768; core[1] is nil for an SCE or LFE.
	// out[0] (and out[1] for a channel pair or when StereoOut is set)
	// receive OutRate/CoreRate * 1024 samples (2048 for dual-rate SBR,
	// 1024 when downsampled) in the same scale. The tool must always
	// fill out, also for elements without SBR data (an LFE, or frames
	// before the first sbr_header): the core resampled to OutRate (the
	// QMF analysis and synthesis banks without high band) is right then.
	// It must not keep references to the slices.
	Synthesize(core, out [2][]float32)
	// Reset clears all inter-frame state (QMF delay lines, envelopes,
	// PS history) after a discontinuity.
	Reset()
}

// newSBRTool creates the SBR tool for a channel element (set by
// sbr_tool.go's init function; nil means no SBR). Each Decoder copies it
// in NewDecoder (tests replace the copy).
var newSBRTool func(p sbrParams) sbrTool

// sbrUsable reports whether SBR can run on the configuration: a tool is
// present, frames have 1024 samples (SBR with 960-sample frames is not
// supported) and the dual-rate output does not exceed 96 kHz.
func (d *Decoder) sbrUsable() bool {
	return d.newSBR != nil && d.frameLen == 1024 && 2*d.cfg.SampleRate <= 96000
}

// handleSBR processes an EXT_SBR_DATA(_CRC) fill element of cnt bytes
// (extension_type included) at r that belongs to element ei. The caller
// skips to the end of the fill element afterwards, so the payload is
// always consumed in bounded time whether or not a tool reads it.
func (d *Decoder) handleSBR(r *bitReader, ei, cnt int, crc bool) {
	le := &d.lay.elems[ei]
	if le.typ == idLFE || !d.sbrUsable() || cnt > maxExtPayload {
		return
	}
	if !d.sbrOn {
		// Implicit signalling: SBR data in a stream not declaring it,
		// honoured in the first frame only (as FFmpeg and Chromium do) so
		// the output format does not change mid-stream.
		if d.cfg.SBR == 0 || d.locked {
			return
		}
		d.sbrOn = true
		if d.cfg.PS == -1 && d.lay.channels == 1 {
			d.stereoOut = true
		}
	}
	e := &d.elems[ei]
	if e.sbr == nil {
		e.sbr = d.newElemTool(ei)
	}
	r.read(4) // extension_type
	bits := 8*cnt - 4
	buf := d.extBuf[:(bits+7)/8]
	for i := 0; i < bits/8; i++ {
		buf[i] = byte(r.read(8))
	}
	if rem := bits % 8; rem != 0 {
		buf[len(buf)-1] = byte(r.read(uint(rem)) << uint(8-rem))
	}
	e.sbr.Parse(buf, bits, crc)
}

// newElemTool creates the SBR tool of layout element ei.
func (d *Decoder) newElemTool(ei int) sbrTool {
	le := &d.lay.elems[ei]
	p := sbrParams{
		CoreRate: d.cfg.SampleRate,
		OutRate:  d.cfg.SampleRate * d.outMul(),
		Channels: 1,
		LFE:      le.typ == idLFE,
	}
	if le.typ == idCPE {
		p.Channels = 2
	} else if d.stereoOut {
		p.StereoOut = true
	}
	return d.newSBR(p)
}
