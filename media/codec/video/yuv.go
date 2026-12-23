package video

import (
	"image"
)

// ToRGBA converts f to opaque RGBA (alpha 255, so premultiplied and
// straight are the same) at the frame's own size, writing the pixel (x, y)
// of the frame to dst at dst.Rect.Min + (x, y); pixels outside dst are
// skipped and nothing else in dst is touched.
//
// The YUV matrix and range come from f.Color, read as ISO/IEC 23091-4
// (H.273) codes: BT.601 (5, 6), BT.709 (1), BT.2020 (9; 10 approximated
// by 9), SMPTE 240M (7), FCC (4), YCgCo (8), identity (0 = GBR: Y=G, U=B,
// V=R; a subsampled frame tagged 0 is treated as unspecified because H.273
// does not allow it), chromaticity-derived (12, 13: the primaries'
// matrix); unspecified and unknown codes use BT.709 when f.Height >= 720
// and BT.601 below. Limited range scales Y by 219 and chroma by 224 (times
// 2^(BitDepth-8)) around 16 and 128; full range uses 2^BitDepth - 1.
// 8, 10 and 12-bit input is supported; high bit depths are rounded to 8
// bits (no dithering) and out-of-range samples are clamped.
//
// Chroma is upsampled bilinearly with the MPEG-2 / H.264 / VP9 / AV1
// default siting (co-sited with even luma columns, vertically half-way
// between luma rows for 4:2:0); 4:2:0, 4:2:2, 4:4:0, 4:4:4 and
// monochrome (U and V nil: grey) are handled.
//
// Frames with inconsistent geometry (missing or short luma plane, stride
// below the width, unsupported bit depth) are not drawn; missing or short
// chroma planes or unsupported subsampling draw the luma as grey. No input
// makes it panic. Rows are converted on up to DefaultThreads() goroutines
// (none for small frames); it does not allocate beyond the goroutines.
func ToRGBA(dst *image.RGBA, f *Frame) {
	toRGBA(dst, f)
}

// ToRGBAScaled converts and scales f into the rectangle r of dst (clipped
// to dst.Rect; pixels outside are untouched) in one pass, with the same
// colour handling as ToRGBA. It is the paint path for <video> (object-fit
// already applied by the caller, which passes the destination rectangle in
// device pixels; the aspect ratio is whatever r says).
//
// Destination pixel centres map to source positions as
// (x - r.Min.X + 0.5) * Width / r.Dx() - 0.5 (likewise vertically), with
// chroma positions following the siting above. Per axis, the filter is
// bilinear when the scale factor is at least 0.5 (upscaling or
// downscaling by up to 2x) and an exact area (box) average below; edges
// replicate. When r has the frame's size it is exactly ToRGBA drawn at
// r.Min.
func ToRGBAScaled(dst *image.RGBA, r image.Rectangle, f *Frame) {
	toRGBAScaled(dst, r, f)
}
