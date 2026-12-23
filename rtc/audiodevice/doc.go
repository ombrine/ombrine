// Package audiodevice is the process audio engine for calls: a capture
// loop (reads the microphone in 10 ms frames, runs echo cancellation and
// the other rtc/audioproc stages, fans out to local audio tracks) and a
// render loop (pulls 10 ms from every playing remote stream, mixes, hands
// the mix to the processor as echo reference, writes to a low-latency
// output stream); device switching and loss recovery.
//
// Owner: RX (videoconferencing design, seat 6).
//
// Layering: it does not import platform or rtc/audioproc. The engine
// passes adapters: Config.OpenInput/OpenOutput wrap platform.OpenAudioInput
// and platform.OpenAudio (platform.AudioCapture and platform.AudioStream
// satisfy Input and Output), Config.NewProcessor wraps audioproc.New
// (*audioproc.Processor satisfies Processor).
//
// Threading: one capture loop and one render loop per process, started on
// demand; zero allocation per frame.
//
// Render loop: started by the first AddPlayout and stopped (output
// closed) when the last one is removed; 48 kHz stereo, a soft limiter
// above 0.9, paced by the blocking Output.Write; the mix plus
// AddRenderReference audio goes to every open microphone's processor as
// echo reference. A failing output is reopened (the loop keeps pulling
// at the real-time rate meanwhile). Capture: one loop per open device,
// shared by every source opened on it; a lost device is reopened up to 3
// times, then its sources end.
package audiodevice
