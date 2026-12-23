package audioproc

// Mapping from getUserMedia's audio-processing constraints to a Config.
//
// WEB-MEDIA (media/mstream) runs the constraint selection (exact/ideal,
// fitness distance) and hands the outcome here as tri-state booleans; this
// file decides the UA defaults and what our own processing must do given
// what the capture backend's OS path already does.

// Constraints are the audio-processing members of a MediaTrackConstraints
// set after selection. nil means the page expressed no preference.
type Constraints struct {
	EchoCancellation *bool // also "all" (true) and "remote-only" (true: our reference is call audio plus page audio)
	NoiseSuppression *bool
	AutoGainControl  *bool
}

// Settings is what MediaStreamTrack.getSettings() reports.
type Settings struct {
	EchoCancellation, NoiseSuppression, AutoGainControl bool
}

// OSProcessing says what the capture backend's OS path already applies
// (ptypes.AudioProcessingFlags, copied field by field by the caller because
// rtc packages do not import platform).
type OSProcessing struct {
	EchoCancelled, NoiseSuppressed, GainControlled bool
}

// ResolveConstraints applies the UA defaults, as Chromium does: echo
// cancellation defaults to on, and noise suppression and gain control
// default to the echo cancellation value (so {echoCancellation: false} turns
// all three off unless the page asks for the others explicitly). Checked
// against Chromium 150's getSettings() with its fake device; mstream's
// constraint selection applies the same defaults when it ranks candidates.
// Go callers that have no constraint set (tests, tools) use this.
func ResolveConstraints(c Constraints) Settings {
	s := Settings{EchoCancellation: true}
	if c.EchoCancellation != nil {
		s.EchoCancellation = *c.EchoCancellation
	}
	s.NoiseSuppression, s.AutoGainControl = s.EchoCancellation, s.EchoCancellation
	if c.NoiseSuppression != nil {
		s.NoiseSuppression = *c.NoiseSuppression
	}
	if c.AutoGainControl != nil {
		s.AutoGainControl = *c.AutoGainControl
	}
	return s
}

// ConfigFor builds the processor configuration for resolved settings. A
// stage the OS path already performs is not run again (the settings still
// report it on: the track has the property).
func ConfigFor(s Settings, sampleRate, captureChannels, renderChannels int, os OSProcessing) Config {
	c := Config{
		SampleRate:       sampleRate,
		CaptureChannels:  captureChannels,
		RenderChannels:   renderChannels,
		EchoCancellation: s.EchoCancellation,
		NoiseSuppression: s.NoiseSuppression,
		AutoGainControl:  s.AutoGainControl,
		OS:               os,
	}
	c.HighPass = s.EchoCancellation || s.NoiseSuppression || s.AutoGainControl
	return c
}
