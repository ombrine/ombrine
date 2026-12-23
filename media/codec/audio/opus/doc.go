// Package opus is a pure-Go Opus decoder (RFC 6716 with the RFC 8251
// updates): SILK (narrow/medium/wide band, LBRR, stereo prediction, the
// reference resampler), CELT and hybrid modes, mode/bandwidth/channel
// transitions with redundancy frames, packet loss concealment, OpusHead
// parsing (RFC 7845) and multistream decoding (channel mapping families
// 0, 1, 2 and 255, up to 8 channels).
//
// Two APIs are provided:
//
//   - Decoder implements audio.Decoder (registered for media.CodecOpus)
//     and audio.Concealer for the media pipeline: 48 kHz float32 output
//     in WAVE channel order, pre-skip and DiscardPadding trimming, output
//     gain from OpusHead.
//   - StreamDecoder and MultistreamDecoder are the raw packet APIs
//     (opus_decode_float / opus_multistream_decode_float equivalents) at
//     8, 12, 16, 24 or 48 kHz, with FEC and final-range reporting for
//     conformance testing.
//
// The implementation is a port of libopus (src/opus_decoder.c and
// opus_multistream_decoder.c here; the fixed-point SILK decoder in
// internal/silk; the float CELT decoder in internal/celt; the range
// decoder in internal/ec), distributed under the libopus licence:
//
// Copyright 2001-2023 Xiph.Org, Skype Limited, Octasic,
// Jean-Marc Valin, Timothy B. Terriberry,
// CSIRO, Gregory Maxwell, Mark Borgerding,
// Erik de Castro Lopo, Mozilla, Amazon
//
// Redistribution and use in source and binary forms, with or without
// modification, are permitted provided that the following conditions
// are met:
//
// - Redistributions of source code must retain the above copyright
// notice, this list of conditions and the following disclaimer.
//
// - Redistributions in binary form must reproduce the above copyright
// notice, this list of conditions and the following disclaimer in the
// documentation and/or other materials provided with the distribution.
//
// - Neither the name of Internet Society, IETF or IETF Trust, nor the
// names of specific contributors, may be used to endorse or promote
// products derived from this software without specific prior written
// permission.
//
// THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
// "AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
// LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
// A PARTICULAR PURPOSE ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT
// OWNER OR CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL,
// SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT
// LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE,
// DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY
// THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT
// (INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
// OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
//
// Opus is subject to the royalty-free patent licenses which are
// specified at https://opus-codec.org/license/.
package opus
