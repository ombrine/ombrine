// Package vaapi is the Linux hardware video decode and encode backend:
// it drives the system's VA-API library (libva.so.2 and libva-drm.so.2,
// loaded at run time with github.com/ebitengine/purego; no cgo) on a DRM
// render node (/dev/dri/renderD*).
//
// Owner: seat 9 (LINUX-HWCODEC). Purego is allowed here and in
// platform/darwin only (CLAUDE.md).
//
// Structure:
//
//   - lib_linux.go: dlopen of libva, the function table, VAStatus errors.
//   - exec.go: every libva call runs on one dedicated goroutine per
//     device, locked to its OS thread; callers wait with a timeout, and a
//     device whose call does not come back is marked dead (later calls
//     fail fast instead of piling up behind a hung driver).
//   - device.go: render node discovery, vaInitialize, the capability
//     probe (profiles, entrypoints, config attributes, image formats).
//   - surface.go: surfaces, CPU readback (NV12 to video.Frame I420) and
//     upload for encoding.
//   - h264dec.go / h264enc.go: H.264 decode (media/codec/video/h264syntax
//     parses the stream; VA gets picture, IQ-matrix and slice buffers)
//     and encode (driver rate control, CBR).
//
// Security: the driver is trusted code running in our process, but
// bitstreams are hostile. Every value taken from a bitstream is range
// checked in Go (by h264syntax and again against the device limits
// here) before it is written into a VA parameter buffer; slice data is
// bounded; no driver-reported size is trusted for a copy without a
// check. A missing library, render node or profile simply means the
// codec is not offered: Probe never fails loudly and nothing panics.
//
// Linking: importing purego without cgo on Linux makes the executable
// dynamically linked against the C library (purego's internal fakecgo),
// even when no GPU is present. Build with the tag "novaapi" to compile
// this package as a stub (Probe reports nothing) and keep a fully
// static binary.
//
// The ABI mirrors in types.go transcribe the libva 2.x headers:
//
//	Copyright (c) 2007-2024 Intel Corporation. All Rights Reserved.
//
//	Permission is hereby granted, free of charge, to any person obtaining a
//	copy of this software and associated documentation files (the
//	"Software"), to deal in the Software without restriction, including
//	without limitation the rights to use, copy, modify, merge, publish,
//	distribute, sub license, and/or sell copies of the Software, and to
//	permit persons to whom the Software is furnished to do so, subject to
//	the following conditions:
//
//	The above copyright notice and this permission notice (including the
//	next paragraph) shall be included in all copies or substantial portions
//	of the Software.
//
//	THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS
//	OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF
//	MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NON-INFRINGEMENT.
//	IN NO EVENT SHALL INTEL AND/OR ITS SUPPLIERS BE LIABLE FOR
//	ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT,
//	TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE
//	SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.
package vaapi
