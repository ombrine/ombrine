// Package mediatest exposes the synthetic test container and codecs of
// media/internal/fakemedia to tests outside the media tree (webapi,
// engine). Test-only: never imported by the browser.
package mediatest

import "browser/media/internal/fakemedia"

// Spec describes a synthetic stream (see fakemedia.Spec).
type Spec = fakemedia.Spec

// Codec names of the fake decoders.
const (
	CodecV = fakemedia.CodecV
	CodecA = fakemedia.CodecA
)

var (
	// File encodes a whole progressive file.
	File = fakemedia.File
	// Header encodes the init segment.
	Header = fakemedia.Header
	// EncodeSamples encodes media segment records.
	EncodeSamples = fakemedia.EncodeSamples
	// Register registers the fake container and codecs (idempotent).
	Register = fakemedia.Register
)
