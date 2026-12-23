// Package pixconv converts RGBA rows (image.RGBA.Pix order) to the 32-bit
// pixel layouts window systems consume, two pixels per 64-bit word.
//
// The output alpha byte is always 0xff (the window surfaces are opaque).
// Conversions process min(len(dst), len(src))/4 pixels and never read or
// write past either slice.
package pixconv

import "encoding/binary"

var le = binary.LittleEndian

// The opaque-alpha masks are variables, not constants: with constant
// bytes in the stored word the compiler splits PutUint64 into byte
// stores (several times slower).
var (
	alpha64BGRX uint64 = 0xff000000ff000000
	alpha64XRGB uint64 = 0x000000ff000000ff
)

// RGBAToBGRX converts RGBA pixels to bytes B, G, R, 0xff: XRGB8888 /
// ARGB8888 in little-endian memory order (X11 LSBFirst 24/32-bit TrueColor
// visuals, wl_shm XRGB8888, Windows 32-bit DIBs).
func RGBAToBGRX(dst, src []byte) {
	n := min(len(dst), len(src)) &^ 3
	dst, src = dst[:n], src[:n]
	a := alpha64BGRX
	i := 0
	for ; i+8 <= n; i += 8 {
		v := le.Uint64(src[i : i+8])
		t := (v ^ v>>16) & 0x000000ff000000ff // R^B in the R position
		le.PutUint64(dst[i:i+8], v^(t|t<<16)|a)
	}
	if i < n {
		v := le.Uint32(src[i : i+4])
		t := (v ^ v>>16) & 0xff
		le.PutUint32(dst[i:i+4], v^(t|t<<16)|uint32(a))
	}
}

// RGBAToXRGB converts RGBA pixels to bytes 0xff, R, G, B: XRGB8888 in
// big-endian memory order (X11 MSBFirst 32-bit TrueColor visuals).
func RGBAToXRGB(dst, src []byte) {
	n := min(len(dst), len(src)) &^ 3
	dst, src = dst[:n], src[:n]
	a := alpha64XRGB
	i := 0
	for ; i+8 <= n; i += 8 {
		v := le.Uint64(src[i : i+8])
		le.PutUint64(dst[i:i+8], v<<8&0xffffff00ffffff00|a)
	}
	if i < n {
		v := le.Uint32(src[i : i+4])
		le.PutUint32(dst[i:i+4], v<<8|uint32(a))
	}
}
