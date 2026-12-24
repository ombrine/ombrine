package netload

// Live bodies (Request.Live).
//
// A fetch() response body is a stream that script reads while it
// arrives, and an EventSource connection is a body that lasts as long as
// the page wants it: neither may wait for a sniffing prefix before the
// response is handed over (a chat API's first token, a 20-byte event),
// and neither may be cut off by the fetch timeout, which bounds a
// buffered load as a whole. A Live FetchStream therefore returns as soon
// as the final response's headers are in, its timeout covers only the
// wait for them (the fetchTimer is stopped then, like a navigation that
// turns into a download), and the body that follows is bounded by its
// consumer: the caller reads it chunk by chunk (Stream.Next yields at
// most streamChunk bytes per call) and keeps only a bounded amount
// queued. Request.MaxBodySize, if set, still caps the total; the
// destination defaults do not (they size whole buffered bodies). The
// decompression ratio check still applies. A body the network cut short
// ends with io.ErrUnexpectedEOF so that the caller can report a network
// error rather than a complete body.

// maxLiveStream is the total size cap of a live body without
// MaxBodySize: effectively none (it keeps the LimitReader arithmetic in
// range).
const maxLiveStream = 1 << 62

// liveStreamLimit is the size cap of the streamed part of req's body.
func liveStreamLimit(req *Request, limit int64) int64 {
	if req.Live && req.MaxBodySize <= 0 {
		return maxLiveStream
	}
	return limit
}

// liveHeadersIn stops the fetch timeout of a live stream once the
// response is handed over. If the timeout fired meanwhile, it closes the
// stream and reports false.
func (s *Stream) liveHeadersIn() bool {
	if s.ft.stop() {
		return true
	}
	s.err = ErrTimeout
	s.Close()
	return false
}
