// Package vt binds Apple's VideoToolbox (with CoreMedia, CoreVideo and
// CoreFoundation) through purego, without cgo, for hardware and OS
// software video decode and encode on macOS. It is the macOS backend
// under media/codec/video/hw (adapter in media/codec/video/hw/vt); it
// lives under platform/darwin because purego is allowed only there.
//
// The API is plain Go: compressed data in, NV12 planes out (decoder), and
// I420 planes in, AVCC NAL units out (encoder). Every call is synchronous;
// the adapter adds deadlines. Input must already be validated by the
// caller (media/codec/video/h264 and hevc): this package only checks
// sizes it needs for memory safety.
//
// Owner: HWCODEC (seat 10). Other platform/darwin files are not used.
package vt
