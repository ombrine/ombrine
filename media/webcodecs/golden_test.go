package webcodecs

// Frame checksums of the known clips (TestDecodeClips): SHA-256 over
// each frame's timestamp and tight I420 copy, in output order. The test
// also checks them against the plain decoders' planes.
const (
	wantVP9Frames = 10
	wantVP9Sum    = "c5701fc618fa2b8bdf97e1581a03ad2f12d2de07bc5eb9b48fae2fbb6881b050"
	wantAV1Frames = 10
	wantAV1Sum    = "c8d264984f346c0cd426716cc8643442879953be62cbf13bf1e977abff5c0d03"
)
