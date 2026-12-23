// Package mf is the Windows backend of media/codec/video/hw: H.264 decode
// and encode, and HEVC/VP9/AV1 decode where the system has the decoders,
// through Media Foundation transforms (MFTs). Everything is called through
// syscall and COM vtables (no cgo).
//
// Owner: HWCODEC-API (videoconferencing design, seat 10).
//
// Paths, in the order the registry tries them:
//
//   - Hardware: Microsoft's H.264/HEVC decoder MFTs given a D3D11 device
//     (DXVA), and vendor hardware encoder MFTs (asynchronous, event
//     driven). Decoded GPU surfaces are read back to CPU memory through
//     IMF2DBuffer (copy path first; zero-copy into the compositor later).
//   - Software: the same Microsoft decoder MFTs without a device, and the
//     Microsoft H.264 encoder MFT (CLSID_MSH264EncoderMFT).
//
// Threading: every MFT instance lives on its own OS thread (locked, COM
// MTA); calls are marshalled there with a deadline so a hung driver cannot
// hang the media pipeline (the thread is then abandoned and the stream
// falls back). Input is validated by package hw before it gets here.
//
// The package is empty on other systems.
package mf
