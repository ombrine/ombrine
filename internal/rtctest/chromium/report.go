package chromium

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Report is window.__rtcReport() of the signal test pages (call.html,
// loopback.html; built by pcReport in common.js). Numbers the page leaves
// null decode as zero unless the field is a pointer.
type Report struct {
	Ready bool         `json:"ready"`
	Page  string       `json:"page"` // "call" or "loopback"
	UA    string       `json:"ua"`
	Room  string       `json:"room"`
	Peer  string       `json:"peer"`
	Time  int64        `json:"time"` // Date.now() of the report
	Local []LocalTrack `json:"local"`
	// Conns: call.html keys by remote peer id, loopback.html uses
	// "pc1" (sender) and "pc2" (receiver).
	Conns map[string]ConnReport `json:"conns"`
	Log   []string              `json:"log"` // last lines, "seconds message"

	Raw json.RawMessage `json:"-"`
}

// LocalTrack is one local track of call.html.
type LocalTrack struct {
	Kind       string `json:"kind"`
	Label      string `json:"label"`
	ReadyState string `json:"readyState"`
}

// ConnReport is one RTCPeerConnection.
type ConnReport struct {
	SignalingState     string       `json:"signalingState"`
	ICEConnectionState string       `json:"iceConnectionState"`
	ConnectionState    string       `json:"connectionState"`
	ICEGatheringState  string       `json:"iceGatheringState"`
	SelectedPair       *Pair        `json:"selectedPair"`
	Totals             Totals       `json:"totals"`
	Delta              *Delta       `json:"delta"`
	DC                 *DataChannel `json:"dc"`
	Video              *VideoCheck  `json:"video"`
	Audio              *AudioCheck  `json:"audio"`
}

// Pair is the selected ICE candidate pair (types only, no addresses).
type Pair struct {
	State                    string   `json:"state"`
	Local                    string   `json:"local"`  // host, srflx, prflx, relay
	Remote                   string   `json:"remote"` // same
	Protocol                 string   `json:"protocol"`
	RelayProtocol            string   `json:"relayProtocol"`
	RTTMs                    *float64 `json:"rttMs"`
	AvailableOutgoingBitrate float64  `json:"availableOutgoingBitrate"`
	BytesSent                float64  `json:"bytesSent"`
	BytesReceived            float64  `json:"bytesReceived"`
}

// Totals are cumulative RTP stats keyed "kind:ssrc" (outbound may add
// ":rid").
type Totals struct {
	Inbound  map[string]InboundRTP  `json:"inbound"`
	Outbound map[string]OutboundRTP `json:"outbound"`
}

// InboundRTP is a subset of RTCInboundRtpStreamStats.
type InboundRTP struct {
	Kind                 string  `json:"kind"`
	Codec                string  `json:"codec"` // mimeType, e.g. "video/VP8"
	Bytes                float64 `json:"bytes"`
	Packets              float64 `json:"packets"`
	PacketsLost          float64 `json:"packetsLost"`
	Jitter               float64 `json:"jitter"`
	FramesDecoded        float64 `json:"framesDecoded"`
	FramesDropped        float64 `json:"framesDropped"`
	FramesReceived       float64 `json:"framesReceived"`
	Width                float64 `json:"width"`
	Height               float64 `json:"height"`
	FPS                  float64 `json:"fps"`
	ConcealedSamples     float64 `json:"concealedSamples"`
	TotalSamplesReceived float64 `json:"totalSamplesReceived"`
	NackCount            float64 `json:"nackCount"`
	PliCount             float64 `json:"pliCount"`
	KeyFramesDecoded     float64 `json:"keyFramesDecoded"`
}

// OutboundRTP is a subset of RTCOutboundRtpStreamStats.
type OutboundRTP struct {
	Kind                    string  `json:"kind"`
	Codec                   string  `json:"codec"`
	Bytes                   float64 `json:"bytes"`
	Packets                 float64 `json:"packets"`
	FramesEncoded           float64 `json:"framesEncoded"`
	Width                   float64 `json:"width"`
	Height                  float64 `json:"height"`
	FPS                     float64 `json:"fps"`
	QualityLimitationReason string  `json:"qualityLimitationReason"`
	RetransmittedPackets    float64 `json:"retransmittedPackets"`
	TargetBitrate           float64 `json:"targetBitrate"`
	RID                     string  `json:"rid"`
}

// Delta is the change over the last report interval.
type Delta struct {
	Seconds  float64                       `json:"seconds"`
	Inbound  map[string]map[string]float64 `json:"inbound"`
	Outbound map[string]map[string]float64 `json:"outbound"`
}

// DataChannel is the ping channel state (attachPing in common.js).
type DataChannel struct {
	Label     string   `json:"label"`
	State     string   `json:"state"`
	Sent      int      `json:"sent"`
	Received  int      `json:"received"`
	RTTLastMs *float64 `json:"rttLastMs"`
	RTTAvgMs  *float64 `json:"rttAvgMs"`
	RTTMaxMs  float64  `json:"rttMaxMs"`
}

// VideoCheck is the remote video check (VideoCheck in common.js).
type VideoCheck struct {
	Mode             string   `json:"mode"` // "rvfc" or "poll"
	Frames           int      `json:"frames"`
	FPS              float64  `json:"fps"`
	Width            int      `json:"width"`
	Height           int      `json:"height"`
	MaxFreezeMs      float64  `json:"maxFreezeMs"`
	SinceLastFrameMs *float64 `json:"sinceLastFrameMs"`
	Marker           Marker   `json:"marker"`
}

// Marker counts decoded frame-counter markers.
type Marker struct {
	Valid     int `json:"valid"`
	Invalid   int `json:"invalid"`
	Last      int `json:"last"` // -1 before the first valid marker
	Missing   int `json:"missing"`
	Reordered int `json:"reordered"`
	Repeated  int `json:"repeated"`
}

// Loss is Missing / (Valid - Repeated + Missing); 0 without markers.
func (m Marker) Loss() float64 {
	den := m.Valid - m.Repeated + m.Missing
	if den <= 0 {
		return 0
	}
	return float64(m.Missing) / float64(den)
}

// AudioCheck is the remote audio check (AudioCheck in common.js).
type AudioCheck struct {
	Samples       int       `json:"samples"`
	SilentSamples int       `json:"silentSamples"`
	DominantHz    float64   `json:"dominantHz"`
	Top           []HzCount `json:"top"`
	LastHz        float64   `json:"lastHz"`
	LastDb        float64   `json:"lastDb"`
	RMS           float64   `json:"rms"`
	MaxRMS        float64   `json:"maxRms"`
	ContextState  string    `json:"contextState"`
}

// HzCount is one histogram bucket (10 Hz wide).
type HzCount struct {
	Hz float64 `json:"hz"`
	N  int     `json:"n"`
}

// ParseReport decodes a report document (at most MaxReportBytes).
func ParseReport(raw []byte) (Report, error) {
	var r Report
	if len(raw) > MaxReportBytes {
		return r, fmt.Errorf("chromium: report of %d bytes exceeds %d", len(raw), MaxReportBytes)
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return r, fmt.Errorf("chromium: report: %w", err)
	}
	r.Raw = append(json.RawMessage(nil), raw...)
	return r, nil
}

// ParseRoomReports decodes the {peer: report} document of the signal
// server's GET /report?room=R.
func ParseRoomReports(raw []byte) (map[string]Report, error) {
	if len(raw) > MaxReportBytes {
		return nil, fmt.Errorf("chromium: reports of %d bytes exceed %d", len(raw), MaxReportBytes)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("chromium: room reports: %w", err)
	}
	out := make(map[string]Report, len(m))
	for k, v := range m {
		r, err := ParseReport(v)
		if err != nil {
			return nil, fmt.Errorf("peer %s: %w", k, err)
		}
		out[k] = r
	}
	return out, nil
}

// logTime returns the page time (seconds since load) of the first log
// line whose message equals msg.
func (r Report) logTime(msg string) (float64, bool) {
	for _, l := range r.Log {
		ts, rest, ok := strings.Cut(l, " ")
		if !ok {
			continue
		}
		if rest == msg || strings.HasPrefix(rest, msg+" ") {
			if t, err := strconv.ParseFloat(ts, 64); err == nil {
				return t, true
			}
		}
	}
	return 0, false
}

// ConnectTime is how long call.html took from learning about remote
// ("peer <remote>" log line) to connectionState "connected", from the
// page log. ok is false when either line is missing (the log keeps the
// last 20 lines).
func (r Report) ConnectTime(remote string) (time.Duration, bool) {
	t0, ok0 := r.logTime("peer " + remote)
	t1, ok1 := r.logTime(remote + " connection connected")
	if !ok0 || !ok1 || t1 < t0 {
		return 0, false
	}
	return time.Duration(math.Round((t1-t0)*1e6)) * time.Microsecond, true
}

// ReadyCondition is a JS expression for Peer.WaitFor on call.html: the
// connection to remote ("" = any) is connected and, when asked, the data
// channel has a measured RTT, at least minFrames remote video frames
// carried a valid marker, and the audio check took minAudio samples.
func ReadyCondition(remote string, wantDC bool, minFrames, minAudio int) string {
	return fmt.Sprintf(`(() => {
  const r = window.__rtcReport && window.__rtcReport();
  if (!r || !r.ready || !r.conns) return false;
  const id = %q;
  const c = id ? r.conns[id] : Object.values(r.conns)[0];
  if (!c || c.connectionState !== 'connected') return false;
  if (%t && !(c.dc && c.dc.rttAvgMs != null)) return false;
  if (%d > 0 && !(c.video && c.video.marker.valid >= %d)) return false;
  if (%d > 0 && !(c.audio && c.audio.samples - c.audio.silentSamples >= %d)) return false;
  return true;
})()`, remote, wantDC, minFrames, minFrames, minAudio, minAudio)
}

// InboundCodec returns the codec mimeType of the first inbound stream of
// kind ("audio", "video"), "" if none.
func (c ConnReport) InboundCodec(kind string) string {
	best := ""
	for k, s := range c.Totals.Inbound {
		if s.Kind == kind && (best == "" || k < best) {
			best = k
		}
	}
	if best == "" {
		return ""
	}
	return c.Totals.Inbound[best].Codec
}

// Inbound sums the inbound streams of kind.
func (c ConnReport) Inbound(kind string) InboundRTP {
	var sum InboundRTP
	for _, s := range c.Totals.Inbound {
		if s.Kind != kind {
			continue
		}
		sum.Kind, sum.Codec = s.Kind, s.Codec
		sum.Bytes += s.Bytes
		sum.Packets += s.Packets
		sum.PacketsLost += s.PacketsLost
		sum.FramesDecoded += s.FramesDecoded
		sum.FramesDropped += s.FramesDropped
		sum.FramesReceived += s.FramesReceived
		sum.ConcealedSamples += s.ConcealedSamples
		sum.TotalSamplesReceived += s.TotalSamplesReceived
		sum.NackCount += s.NackCount
		sum.PliCount += s.PliCount
		sum.KeyFramesDecoded += s.KeyFramesDecoded
		sum.Width, sum.Height, sum.FPS = s.Width, s.Height, s.FPS
	}
	return sum
}
