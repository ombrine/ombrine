# media/webaudio

## Requests from WEB-MEDIA (videoconferencing seat 12)

Consumer: webapi/webaudio_stream.go (MediaStreamAudioSourceNode, MediaStreamAudioDestinationNode).

1. DONE 2026-12-23 (streamdest.go, used by webapi/webaudio_stream.go; `at` is time.Now() at the
   quantum). Destination tap node (needed for MediaStreamAudioDestinationNode to carry audio; today its track is
   silent, it delivers no chunks). Something like:

   ```go
   // NewStreamDestination creates a node with one input and zero outputs
   // (channelCount 2, ModeExplicit, InterpSpeakers) that is always rendered
   // while the context runs, connected or not, like AudioDestinationNode
   // inputs. Each rendered quantum of its input (mixed to the node's
   // channelCount) is passed to fn on the render goroutine: bus[c][:frames],
   // valid during the call only; at is the context time of the quantum's
   // first frame mapped to wall-clock time. fn must not block; it is not
   // called while the context is suspended or after Close.
   func (ctx *Context) NewStreamDestination(fn func(bus [][]float32, frames int, at time.Time)) (*Node, error)
   ```

   The binding re-chunks to 10 ms mstream.AudioChunks (interleaved) and delivers them to the track's sinks.
   NumberOfOutputs() must report 0 and Connect from it must fail with ErrIndexSize (the binding currently
   fakes both on a GainNode).

2. Non-blocking external-input source node (so MediaStreamAudioSourceNode needs no flush workaround).
   MediaSink.Write blocks while its 500 ms ring is full, but MediaStream sinks run on capture goroutines
   that must never block. Either an option on OpenMediaSink or a new constructor, e.g.:

   ```go
   // NewStreamSource creates a source node (0 inputs, 1 output, channelCount
   // 2, ModeMax) fed by Push. Push never blocks: it resamples to the context
   // rate and appends; past maxQueue of queued audio it drops the oldest
   // frames (drop-oldest), so a suspended or stalled context keeps only the
   // most recent audio. Close detaches it (the node outputs silence).
   func (ctx *Context) NewStreamSource(maxQueue time.Duration) (*Node, *StreamInput, error)
   func (s *StreamInput) Push(interleaved []float32, sampleRate, channels int)
   func (s *StreamInput) Close()
   ```

   The node's Kind should be "MediaStreamAudioSourceNode" (the binding sets Node.Kind itself today, since
   it reuses NewMediaElementSource).
