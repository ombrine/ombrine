// Package spec holds the constants and tables of the AV1 bitstream
// specification (AOMedia, https://aomediacodec.github.io/av1-spec/) under
// their specification names, so code in the av1 packages can be checked
// against the text. The av1 packages dot-import it.
//
// tables_gen.go is generated from the markdown sources of the specification
// (github.com/AOMediaCodec/av1-spec) by gentables.py:
//
//	python3 gentables.py path/to/av1-spec tables_gen.go && gofmt -w tables_gen.go
//
// Constants defined by expressions in the specification (MAX_TILE_AREA,
// SUPERRES_SCALE_MASK, the SINPI values, ...) are not generated; the
// packages that need them define them locally. Wedge_Codebook is skipped.
package spec
