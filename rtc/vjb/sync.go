package vjb

import "time"

// Lip sync (libwebrtc's RtpStreamsSynchronizer, reformulated on playout
// timestamps). For each stream of a sync group, the RTCP sender report
// maps an RTP timestamp to the sender's NTP clock, so the capture time of
// the media being played is known. Audio and video are in sync when the
// time from capture to playout is the same for both:
//
//	Da = (audio play time + output latency) - capture(audio ts playing)
//	Dv = video render time - capture(video ts rendered)
//
// Da - Dv > 0 means audio plays later than video for the same capture
// instant: video gets extra delay (or audio's extra delay shrinks), and
// the reverse. Steps are at most MaxSyncStep per Update (called about once
// per second), and only one side carries extra delay at a time.

// StreamTiming is what Sync needs from one stream (neteq.Playout and
// vjb.Playout carry these fields).
type StreamTiming struct {
	RTPTimestamp uint32
	At           time.Time
	ClockRate    int
	Valid        bool
	SRNTP        uint64
	SRRTP        uint32
	HaveSR       bool
}

// Timing converts a video Playout.
func (p Playout) Timing() StreamTiming {
	return StreamTiming{p.RTPTimestamp, p.At, p.ClockRate, p.Valid, p.SRNTP, p.SRRTP, p.HaveSR}
}

const (
	// MaxSyncStep bounds one correction (libwebrtc: 80 ms per second).
	MaxSyncStep = 80 * time.Millisecond
	// MaxSyncDelay bounds the extra delay either side may get.
	MaxSyncDelay  = 2 * time.Second
	syncDeadband  = 5 * time.Millisecond
	syncFilterLen = 4
	maxSRAge      = 5 * time.Minute // in RTP time: older mappings are not trusted
)

// Sync computes lip-sync delays for one audio and one video stream.
type Sync struct {
	audioExtra, videoExtra time.Duration
	hist                   [syncFilterLen]time.Duration
	n                      int
	pos                    int
	LastDiff               time.Duration // last measured Da - Dv (filtered)
}

// ntpDur converts a 64-bit NTP timestamp to a duration since the NTP era.
func ntpDur(ntp uint64) time.Duration {
	sec := int64(ntp >> 32)
	frac := int64(ntp & 0xffffffff)
	return time.Duration(sec)*time.Second + time.Duration(frac*int64(time.Second)>>32)
}

// captureTime returns the sender NTP time of the media being played.
func captureTime(t StreamTiming) (time.Duration, bool) {
	if !t.Valid || !t.HaveSR || t.ClockRate <= 0 {
		return 0, false
	}
	d := int64(int32(t.RTPTimestamp - t.SRRTP))
	off := time.Duration(d * int64(time.Second) / int64(t.ClockRate))
	if off > maxSRAge || off < -maxSRAge {
		return 0, false
	}
	return ntpDur(t.SRNTP) + off, true
}

// Update measures the offset and returns the extra delays to apply:
// audioDelay to neteq.Stream.SetSyncDelay, videoDelay to
// vjb.Stream.SetSyncOffset. ok is false when either stream lacks a sender
// report or has not played yet (the delays are unchanged).
func (s *Sync) Update(audio, video StreamTiming, audioOutputLatency time.Duration) (audioDelay, videoDelay time.Duration, ok bool) {
	na, ok1 := captureTime(audio)
	nv, ok2 := captureTime(video)
	if !ok1 || !ok2 {
		return s.audioExtra, s.videoExtra, false
	}
	// Wall-clock minus NTP: the clock offset cancels in the difference.
	da := audio.At.Add(audioOutputLatency).UnixNano() - int64(na)
	dv := video.At.UnixNano() - int64(nv)
	diff := time.Duration(da - dv)
	if diff > 10*time.Second || diff < -10*time.Second {
		return s.audioExtra, s.videoExtra, false // implausible (bad SR)
	}
	s.hist[s.pos] = diff
	s.pos = (s.pos + 1) % syncFilterLen
	s.n = min(s.n+1, syncFilterLen)
	var sum time.Duration
	for _, v := range s.hist[:s.n] {
		sum += v
	}
	diff = sum / time.Duration(s.n)
	s.LastDiff = diff
	if diff > syncDeadband || diff < -syncDeadband {
		step := min(max(diff, -MaxSyncStep), MaxSyncStep)
		if step > 0 {
			// Audio is late: shrink audio's extra delay first, then delay video.
			cut := min(step, s.audioExtra)
			s.audioExtra -= cut
			s.videoExtra = min(s.videoExtra+step-cut, MaxSyncDelay)
		} else {
			step = -step
			cut := min(step, s.videoExtra)
			s.videoExtra -= cut
			s.audioExtra = min(s.audioExtra+step-cut, MaxSyncDelay)
		}
		// The correction changes the next measurements: restart the filter.
		s.n, s.pos = 0, 0
	}
	return s.audioExtra, s.videoExtra, true
}
