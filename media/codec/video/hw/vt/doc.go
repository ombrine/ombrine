// Package vt is the macOS backend of media/codec/video/hw: VideoToolbox
// H.264 and HEVC decode (hardware where present, Apple's software decoders
// otherwise) and H.264 encode, through the purego bindings in
// platform/darwin/vt. Importing it registers the backend (darwin only).
//
// VideoToolbox returns decoded frames in decode order; the capability says
// DecodeOrder so the hw wrapper reorders by PTS. Every call runs with a
// deadline so a wedged system decoder cannot hang the caller.
package vt
