package webm

import (
	"encoding/binary"
	"errors"
	"math"
)

// Element IDs (with their length-marker bits, as the Matroska spec writes
// them).
const (
	idEBML               = 0x1A45DFA3
	idEBMLVersion        = 0x4286
	idEBMLReadVersion    = 0x42F7
	idEBMLMaxIDLength    = 0x42F2
	idEBMLMaxSizeLength  = 0x42F3
	idDocType            = 0x4282
	idDocTypeVersion     = 0x4287
	idDocTypeReadVersion = 0x4285
	idVoid               = 0xEC
	idCRC32              = 0xBF

	idSegment = 0x18538067

	idSeekHead     = 0x114D9B74
	idSeek         = 0x4DBB
	idSeekID       = 0x53AB
	idSeekPosition = 0x53AC

	idInfo           = 0x1549A966
	idTimestampScale = 0x2AD7B1
	idDuration       = 0x4489

	idTracks              = 0x1654AE6B
	idTrackEntry          = 0xAE
	idTrackNumber         = 0xD7
	idTrackType           = 0x83
	idFlagEnabled         = 0xB9
	idFlagDefault         = 0x88
	idDefaultDuration     = 0x23E383
	idTrackTimestampScale = 0x23314F
	idName                = 0x536E
	idLanguage            = 0x22B59C
	idLanguageIETF        = 0x22B59D
	idCodecID             = 0x86
	idCodecPrivate        = 0x63A2
	idCodecDelay          = 0x56AA
	idSeekPreRoll         = 0x56BB
	idVideo               = 0xE0
	idAudio               = 0xE1
	idContentEncodings    = 0x6D80

	idPixelWidth    = 0xB0
	idPixelHeight   = 0xBA
	idDisplayWidth  = 0x54B0
	idDisplayHeight = 0x54BA
	idDisplayUnit   = 0x54B2
	idColour        = 0x55B0

	idMatrixCoefficients      = 0x55B1
	idBitsPerChannel          = 0x55B2
	idRange                   = 0x55B9
	idTransferCharacteristics = 0x55BA
	idPrimaries               = 0x55BB

	idSamplingFrequency       = 0xB5
	idOutputSamplingFrequency = 0x78B5
	idChannels                = 0x9F
	idBitDepth                = 0x6264

	idContentEncoding      = 0x6240
	idContentEncodingOrder = 0x5031
	idContentEncodingScope = 0x5032
	idContentEncodingType  = 0x5033
	idContentCompression   = 0x5034
	idContentCompAlgo      = 0x4254
	idContentCompSettings  = 0x4255
	idContentEncryption    = 0x5035

	idCluster        = 0x1F43B675
	idTimestamp      = 0xE7
	idSilentTracks   = 0x5854
	idPosition       = 0xA7
	idPrevSize       = 0xAB
	idSimpleBlock    = 0xA3
	idBlockGroup     = 0xA0
	idBlock          = 0xA1
	idBlockVirtual   = 0xA2
	idBlockAdditions = 0x75A1
	idBlockDuration  = 0x9B
	idReferenceBlock = 0xFB
	idDiscardPadding = 0x75A2
	idEncryptedBlock = 0xAF

	idCues                = 0x1C53BB6B
	idCuePoint            = 0xBB
	idCueTime             = 0xB3
	idCueTrackPositions   = 0xB7
	idCueTrack            = 0xF7
	idCueClusterPosition  = 0xF1
	idCueRelativePosition = 0xF0

	idChapters    = 0x1043A770
	idTags        = 0x1254C367
	idAttachments = 0x1941A469
)

// unknownSize is the decoded value of an all-ones EBML size.
const unknownSize = -1

var (
	errVint      = errors.New("webm: invalid EBML variable-size integer")
	errShort     = errors.New("webm: element extends past its parent")
	errUnknown   = errors.New("webm: unknown size not allowed here")
	errTruncated = errors.New("webm: truncated element header")
)

// vintLen returns the encoded length of the EBML variable-size integer
// starting with byte b0 (1..8), or 0 when b0 is 0 (length > 8: invalid).
func vintLen(b0 byte) int {
	if b0 == 0 {
		return 0
	}
	n := 1
	for m := byte(0x80); b0&m == 0; m >>= 1 {
		n++
	}
	return n
}

// readID decodes an element ID (marker bits kept). It returns the ID and
// its length; n == 0 means b is too short, n < 0 an invalid ID.
func readID(b []byte) (id uint32, n int) {
	if len(b) == 0 {
		return 0, 0
	}
	l := vintLen(b[0])
	if l == 0 || l > 4 {
		return 0, -1
	}
	if len(b) < l {
		return 0, 0
	}
	for i := 0; i < l; i++ {
		id = id<<8 | uint32(b[i])
	}
	return id, l
}

// readSize decodes an element data size: unknownSize for the reserved
// all-ones value. n == 0: b too short; n < 0: invalid (longer than
// maxLen bytes).
func readSize(b []byte, maxLen int) (size int64, n int) {
	if len(b) == 0 {
		return 0, 0
	}
	l := vintLen(b[0])
	if l == 0 || l > maxLen {
		return 0, -1
	}
	if len(b) < l {
		return 0, 0
	}
	v := uint64(b[0]) & (0xFF >> l)
	allOnes := v == 0xFF>>l
	for i := 1; i < l; i++ {
		v = v<<8 | uint64(b[i])
		allOnes = allOnes && b[i] == 0xFF
	}
	if allOnes {
		return unknownSize, l
	}
	// At most 56 value bits: always fits int64.
	return int64(v), l
}

// readHeaderBytes decodes an element header (ID + size) from b. n == 0
// means b is too short; err != nil an invalid header.
func readHeaderBytes(b []byte, maxSizeLen int) (id uint32, size int64, n int, err error) {
	id, il := readID(b)
	if il < 0 {
		return 0, 0, 0, errVint
	}
	if il == 0 {
		return 0, 0, 0, nil
	}
	size, sl := readSize(b[il:], maxSizeLen)
	if sl < 0 {
		return 0, 0, 0, errVint
	}
	if sl == 0 {
		return 0, 0, 0, nil
	}
	return id, size, il + sl, nil
}

// elemIter walks the children of an in-memory master element. Unknown
// sizes and children larger than the parent are errors.
type elemIter struct {
	b   []byte
	off int
	err error
}

// next returns the next child; ok is false at the end or on error (see
// it.err).
func (it *elemIter) next() (id uint32, data []byte, ok bool) {
	if it.err != nil || it.off >= len(it.b) {
		return 0, nil, false
	}
	id, size, n, err := readHeaderBytes(it.b[it.off:], 8)
	switch {
	case err != nil:
		it.err = err
		return 0, nil, false
	case n == 0:
		it.err = errShort
		return 0, nil, false
	case size == unknownSize:
		it.err = errUnknown
		return 0, nil, false
	}
	start := it.off + n
	if size > int64(len(it.b)-start) {
		it.err = errShort
		return 0, nil, false
	}
	it.off = start + int(size)
	return id, it.b[start:it.off:it.off], true
}

// Scalar decoders. Matroska integers are 0-8 bytes big-endian; a
// zero-length integer is 0.

func getUint(b []byte) (uint64, bool) {
	if len(b) > 8 {
		return 0, false
	}
	var v uint64
	for _, c := range b {
		v = v<<8 | uint64(c)
	}
	return v, true
}

func getInt(b []byte) (int64, bool) {
	if len(b) > 8 {
		return 0, false
	}
	if len(b) == 0 {
		return 0, true
	}
	v := int64(int8(b[0]))
	for _, c := range b[1:] {
		v = v<<8 | int64(c)
	}
	return v, true
}

func getFloat(b []byte) (float64, bool) {
	switch len(b) {
	case 0:
		return 0, true
	case 4:
		return float64(math.Float32frombits(binary.BigEndian.Uint32(b))), true
	case 8:
		return math.Float64frombits(binary.BigEndian.Uint64(b)), true
	}
	return 0, false
}

// getString decodes a Matroska string / UTF-8 element (NUL padding
// stripped, capped).
func getString(b []byte) string {
	for i, c := range b {
		if c == 0 {
			b = b[:i]
			break
		}
	}
	if len(b) > 256 {
		b = b[:256]
	}
	return string(b)
}

// uintIn returns the unsigned value of b clamped to [0, max]; ok false for
// malformed integers.
func uintIn(b []byte, max uint64) (uint64, bool) {
	v, ok := getUint(b)
	if !ok {
		return 0, false
	}
	if v > max {
		v = max
	}
	return v, true
}
