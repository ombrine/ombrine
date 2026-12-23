package ccitt

// Code tables of ITU-T T.4 (white and black run lengths, extended makeup
// codes, 2D mode codes). Each code is given as its bit string; init builds
// direct lookup tables from them.

type runCode struct {
	code string
	run  int
}

// whiteCodes holds the white terminating (0-63) and makeup (64-1728) codes.
var whiteCodes = []runCode{
	{"00110101", 0}, {"000111", 1}, {"0111", 2}, {"1000", 3},
	{"1011", 4}, {"1100", 5}, {"1110", 6}, {"1111", 7},
	{"10011", 8}, {"10100", 9}, {"00111", 10}, {"01000", 11},
	{"001000", 12}, {"000011", 13}, {"110100", 14}, {"110101", 15},
	{"101010", 16}, {"101011", 17}, {"0100111", 18}, {"0001100", 19},
	{"0001000", 20}, {"0010111", 21}, {"0000011", 22}, {"0000100", 23},
	{"0101000", 24}, {"0101011", 25}, {"0010011", 26}, {"0100100", 27},
	{"0011000", 28}, {"00000010", 29}, {"00000011", 30}, {"00011010", 31},
	{"00011011", 32}, {"00010010", 33}, {"00010011", 34}, {"00010100", 35},
	{"00010101", 36}, {"00010110", 37}, {"00010111", 38}, {"00101000", 39},
	{"00101001", 40}, {"00101010", 41}, {"00101011", 42}, {"00101100", 43},
	{"00101101", 44}, {"00000100", 45}, {"00000101", 46}, {"00001010", 47},
	{"00001011", 48}, {"01010010", 49}, {"01010011", 50}, {"01010100", 51},
	{"01010101", 52}, {"00100100", 53}, {"00100101", 54}, {"01011000", 55},
	{"01011001", 56}, {"01011010", 57}, {"01011011", 58}, {"01001010", 59},
	{"01001011", 60}, {"00110010", 61}, {"00110011", 62}, {"00110100", 63},
	{"11011", 64}, {"10010", 128}, {"010111", 192}, {"0110111", 256},
	{"00110110", 320}, {"00110111", 384}, {"01100100", 448}, {"01100101", 512},
	{"01101000", 576}, {"01100111", 640}, {"011001100", 704}, {"011001101", 768},
	{"011010010", 832}, {"011010011", 896}, {"011010100", 960}, {"011010101", 1024},
	{"011010110", 1088}, {"011010111", 1152}, {"011011000", 1216}, {"011011001", 1280},
	{"011011010", 1344}, {"011011011", 1408}, {"010011000", 1472}, {"010011001", 1536},
	{"010011010", 1600}, {"011000", 1664}, {"010011011", 1728},
}

// blackCodes holds the black terminating (0-63) and makeup (64-1728) codes.
var blackCodes = []runCode{
	{"0000110111", 0}, {"010", 1}, {"11", 2}, {"10", 3},
	{"011", 4}, {"0011", 5}, {"0010", 6}, {"00011", 7},
	{"000101", 8}, {"000100", 9}, {"0000100", 10}, {"0000101", 11},
	{"0000111", 12}, {"00000100", 13}, {"00000111", 14}, {"000011000", 15},
	{"0000010111", 16}, {"0000011000", 17}, {"0000001000", 18}, {"00001100111", 19},
	{"00001101000", 20}, {"00001101100", 21}, {"00000110111", 22}, {"00000101000", 23},
	{"00000010111", 24}, {"00000011000", 25}, {"000011001010", 26}, {"000011001011", 27},
	{"000011001100", 28}, {"000011001101", 29}, {"000001101000", 30}, {"000001101001", 31},
	{"000001101010", 32}, {"000001101011", 33}, {"000011010010", 34}, {"000011010011", 35},
	{"000011010100", 36}, {"000011010101", 37}, {"000011010110", 38}, {"000011010111", 39},
	{"000001101100", 40}, {"000001101101", 41}, {"000011011010", 42}, {"000011011011", 43},
	{"000001010100", 44}, {"000001010101", 45}, {"000001010110", 46}, {"000001010111", 47},
	{"000001100100", 48}, {"000001100101", 49}, {"000001010010", 50}, {"000001010011", 51},
	{"000000100100", 52}, {"000000110111", 53}, {"000000111000", 54}, {"000000100111", 55},
	{"000000101000", 56}, {"000001011000", 57}, {"000001011001", 58}, {"000000101011", 59},
	{"000000101100", 60}, {"000001011010", 61}, {"000001100110", 62}, {"000001100111", 63},
	{"0000001111", 64}, {"000011001000", 128}, {"000011001001", 192}, {"000001011011", 256},
	{"000000110011", 320}, {"000000110100", 384}, {"000000110101", 448}, {"0000001101100", 512},
	{"0000001101101", 576}, {"0000001001010", 640}, {"0000001001011", 704}, {"0000001001100", 768},
	{"0000001001101", 832}, {"0000001110010", 896}, {"0000001110011", 960}, {"0000001110100", 1024},
	{"0000001110101", 1088}, {"0000001110110", 1152}, {"0000001110111", 1216}, {"0000001010010", 1280},
	{"0000001010011", 1344}, {"0000001010100", 1408}, {"0000001010101", 1472}, {"0000001011010", 1536},
	{"0000001011011", 1600}, {"0000001100100", 1664}, {"0000001100101", 1728},
}

// extMakeupCodes are the extended makeup codes shared by both colours.
var extMakeupCodes = []runCode{
	{"00000001000", 1792}, {"00000001100", 1856}, {"00000001101", 1920},
	{"000000010010", 1984}, {"000000010011", 2048}, {"000000010100", 2112},
	{"000000010101", 2176}, {"000000010110", 2240}, {"000000010111", 2304},
	{"000000011100", 2368}, {"000000011101", 2432}, {"000000011110", 2496},
	{"000000011111", 2560},
}

// Special run-table values.
const (
	runInvalid = -1
	runEOL     = -2 // 000000000001
	runUncomp  = -3 // 000000001111: 1D extension, uncompressed mode
)

const (
	codeEOL       = "000000000001"
	codeUncomp1D  = "000000001111"
	codeUncomp2D  = "0000001111"
	whiteBits     = 12
	blackBits     = 13
	modeBits      = 7
	eolValue      = 0x001 // EOL as a 12-bit value
	eofbValue     = 0x001001
	maxMakeupStep = 2560
)

// 2D mode values.
const (
	modeInvalid = iota
	modePass
	modeHoriz
	modeV0
	modeVR1
	modeVR2
	modeVR3
	modeVL1
	modeVL2
	modeVL3
	modeExt // 0000001: extension (uncompressed mode or other) or EOL; resolved separately
)

var modeCodes = []runCode{
	{"0001", modePass}, {"001", modeHoriz}, {"1", modeV0},
	{"011", modeVR1}, {"000011", modeVR2}, {"0000011", modeVR3},
	{"010", modeVL1}, {"000010", modeVL2}, {"0000010", modeVL3},
}

// tabEntry is a lookup-table slot: code length in bits (0 = no code) and
// run length or mode value.
type tabEntry struct {
	n   uint8
	val int16
}

var (
	whiteTab [1 << whiteBits]tabEntry
	blackTab [1 << blackBits]tabEntry
	modeTab  [1 << modeBits]tabEntry
)

func bitsOf(s string) uint32 {
	var v uint32
	for i := 0; i < len(s); i++ {
		v = v<<1 | uint32(s[i]-'0')
	}
	return v
}

// fill stores e for every index of a width-bit table whose prefix is code.
// It reports whether a slot was already taken (a table collision).
func fill(tab []tabEntry, width int, code string, val int) bool {
	shift := width - len(code)
	base := bitsOf(code) << shift
	ok := true
	for i := uint32(0); i < 1<<shift; i++ {
		if tab[base|i].n != 0 {
			ok = false
		}
		tab[base|i] = tabEntry{n: uint8(len(code)), val: int16(val)}
	}
	return ok
}

// buildTables fills the lookup tables and reports whether they were
// collision free (checked by tests).
func buildTables() bool {
	ok := true
	for _, c := range whiteCodes {
		ok = fill(whiteTab[:], whiteBits, c.code, c.run) && ok
	}
	for _, c := range blackCodes {
		ok = fill(blackTab[:], blackBits, c.code, c.run) && ok
	}
	for _, c := range extMakeupCodes {
		ok = fill(whiteTab[:], whiteBits, c.code, c.run) && ok
		ok = fill(blackTab[:], blackBits, c.code, c.run) && ok
	}
	for _, t := range []struct {
		code string
		val  int
	}{{codeEOL, runEOL}, {codeUncomp1D, runUncomp}} {
		ok = fill(whiteTab[:], whiteBits, t.code, t.val) && ok
		ok = fill(blackTab[:], blackBits, t.code, t.val) && ok
	}
	for _, c := range modeCodes {
		ok = fill(modeTab[:], modeBits, c.code, c.run) && ok
	}
	ok = fill(modeTab[:], modeBits, "0000001", modeExt) && ok
	return ok
}

var tablesOK = buildTables()
