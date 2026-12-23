package v4l2

import "browser/platform/internal/ptypes"

// fourcc builds a V4L2 pixel format code (v4l2_fourcc).
func fourcc(s string) uint32 {
	return uint32(s[0]) | uint32(s[1])<<8 | uint32(s[2])<<16 | uint32(s[3])<<24
}

// Pixel formats the backend can deliver.
var (
	fccYUYV  = fourcc("YUYV") // V4L2_PIX_FMT_YUYV: packed Y0 U Y1 V
	fccUYVY  = fourcc("UYVY") // V4L2_PIX_FMT_UYVY
	fccNV12  = fourcc("NV12") // V4L2_PIX_FMT_NV12: Y plane + UV plane (single buffer)
	fccNV21  = fourcc("NV21") // V4L2_PIX_FMT_NV21
	fccYU12  = fourcc("YU12") // V4L2_PIX_FMT_YUV420: Y, U, V planes
	fccYV12  = fourcc("YV12") // V4L2_PIX_FMT_YVU420: Y, V, U planes
	fccMJPEG = fourcc("MJPG") // V4L2_PIX_FMT_MJPEG
	fccJPEG  = fourcc("JPEG") // V4L2_PIX_FMT_JPEG (some older drivers)
)

// fourccPix maps a fourcc to the pixel format listed in DeviceInfo
// (what the camera delivers). YV12 is listed (and delivered) as I420
// with the chroma planes swapped.
func fourccPix(f uint32) ptypes.PixelFormat {
	switch f {
	case fccYUYV:
		return ptypes.PixYUY2
	case fccUYVY:
		return ptypes.PixUYVY
	case fccNV12:
		return ptypes.PixNV12
	case fccNV21:
		return ptypes.PixNV21
	case fccYU12, fccYV12:
		return ptypes.PixI420
	case fccMJPEG, fccJPEG:
		return ptypes.PixMJPEG
	}
	return ptypes.PixUnknown
}

// deliveredPix is the pixel format of delivered frames: MJPEG is decoded
// to I420 inside the backend.
func deliveredPix(f uint32) ptypes.PixelFormat {
	p := fourccPix(f)
	if p == ptypes.PixMJPEG {
		return ptypes.PixI420
	}
	return p
}

func isJPEG(f uint32) bool { return f == fccMJPEG || f == fccJPEG }
