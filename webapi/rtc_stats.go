package webapi

// WebRTC bindings: RTCStatsReport.
//
// The core reports pc.Stats objects (type plus members by IDL name). The
// binding is the exposure point: only the stats types and members below
// reach script, which keeps internal or secret values (ICE passwords,
// keys) out of reports whatever the core puts in them, and makes our
// reports match the members Chromium exposes (webrtc-stats plus the few
// non-standard members Chromium still ships without a flag). Values are
// converted to numbers, strings, booleans and, for record members
// (qualityLimitationDurations), plain objects; anything else is dropped.

import (
	"math"
	"sort"
	"time"

	"browser/js"
	"browser/rtc/pc"
)

// rtcRTPStream are the members of RTCRtpStreamStats.
var rtcRTPStream = []string{"ssrc", "kind", "transportId", "codecId"}

// rtcReceivedRTP are RTCReceivedRtpStreamStats' members.
var rtcReceivedRTP = []string{"packetsReceived", "packetsReceivedWithEct1", "packetsReceivedWithCe",
	"packetsReportedAsLost", "packetsReportedAsLostButRecovered", "packetsLost", "jitter"}

// rtcStatsMembers lists the exposed members of each RTCStatsType (besides
// id, type and timestamp).
var rtcStatsMembers = map[string][]string{
	"codec": {"payloadType", "transportId", "mimeType", "clockRate", "channels", "sdpFmtpLine"},
	"inbound-rtp": cat(rtcRTPStream, rtcReceivedRTP, []string{
		"trackIdentifier", "mid", "remoteId", "framesDecoded", "keyFramesDecoded", "framesRendered",
		"framesDropped", "frameWidth", "frameHeight", "framesPerSecond", "qpSum", "totalDecodeTime",
		"totalInterFrameDelay", "totalSquaredInterFrameDelay", "pauseCount", "totalPausesDuration",
		"freezeCount", "totalFreezesDuration", "lastPacketReceivedTimestamp", "headerBytesReceived",
		"packetsDiscarded", "fecBytesReceived", "fecPacketsReceived", "fecPacketsDiscarded", "bytesReceived",
		"nackCount", "firCount", "pliCount", "totalProcessingDelay", "estimatedPlayoutTimestamp",
		"jitterBufferDelay", "jitterBufferTargetDelay", "jitterBufferEmittedCount", "jitterBufferMinimumDelay",
		"totalSamplesReceived", "concealedSamples", "silentConcealedSamples", "concealmentEvents",
		"insertedSamplesForDeceleration", "removedSamplesForAcceleration", "audioLevel", "totalAudioEnergy",
		"totalSamplesDuration", "framesReceived", "decoderImplementation", "playoutId",
		"powerEfficientDecoder", "framesAssembledFromMultiplePackets", "totalAssemblyTime",
		"retransmittedPacketsReceived", "retransmittedBytesReceived", "rtxSsrc", "fecSsrc",
		"totalCorruptionProbability", "totalSquaredCorruptionProbability", "corruptionMeasurements",
	}),
	"outbound-rtp": cat(rtcRTPStream, []string{
		"packetsSent", "bytesSent", "packetsSentWithEct1",
		"mid", "mediaSourceId", "remoteId", "rid", "encodingIndex", "headerBytesSent",
		"retransmittedPacketsSent", "retransmittedBytesSent", "rtxSsrc", "targetBitrate",
		"totalEncodedBytesTarget", "frameWidth", "frameHeight", "framesPerSecond", "framesSent",
		"hugeFramesSent", "framesEncoded", "keyFramesEncoded", "qpSum", "psnrSum", "psnrMeasurements",
		"totalEncodeTime", "totalPacketSendDelay", "qualityLimitationReason", "qualityLimitationDurations",
		"qualityLimitationResolutionChanges", "nackCount", "firCount", "pliCount", "encoderImplementation",
		"powerEfficientEncoder", "active", "scalabilityMode",
	}),
	"remote-inbound-rtp": cat(rtcRTPStream, rtcReceivedRTP, []string{
		"localId", "roundTripTime", "totalRoundTripTime", "fractionLost", "roundTripTimeMeasurements",
		"packetsWithBleachedEct1Marking",
	}),
	"remote-outbound-rtp": cat(rtcRTPStream, []string{
		"packetsSent", "bytesSent", "localId", "remoteTimestamp", "reportsSent", "roundTripTime",
		"totalRoundTripTime", "roundTripTimeMeasurements",
	}),
	"media-source": {"trackIdentifier", "kind", "audioLevel", "totalAudioEnergy", "totalSamplesDuration",
		"echoReturnLoss", "echoReturnLossEnhancement", "width", "height", "frames", "framesPerSecond"},
	"media-playout": {"kind", "synthesizedSamplesDuration", "synthesizedSamplesEvents", "totalSamplesDuration",
		"totalPlayoutDelay", "totalSamplesCount"},
	"peer-connection": {"dataChannelsOpened", "dataChannelsClosed"},
	"data-channel": {"label", "protocol", "dataChannelIdentifier", "state", "messagesSent", "bytesSent",
		"messagesReceived", "bytesReceived"},
	"transport": {"packetsSent", "packetsReceived", "bytesSent", "bytesReceived", "iceRole",
		"iceLocalUsernameFragment", "dtlsState", "iceState", "selectedCandidatePairId", "localCertificateId",
		"remoteCertificateId", "tlsVersion", "dtlsCipher", "dtlsRole", "srtpCipher",
		"selectedCandidatePairChanges", "ccfbMessagesSent", "ccfbMessagesReceived"},
	"candidate-pair": {"transportId", "localCandidateId", "remoteCandidateId", "state", "nominated",
		"packetsSent", "packetsReceived", "bytesSent", "bytesReceived", "lastPacketSentTimestamp",
		"lastPacketReceivedTimestamp", "totalRoundTripTime", "currentRoundTripTime",
		"availableOutgoingBitrate", "availableIncomingBitrate", "requestsReceived", "requestsSent",
		"responsesReceived", "responsesSent", "consentRequestsSent", "packetsDiscardedOnSend",
		"bytesDiscardedOnSend", "writable"},
	"local-candidate":  rtcCandidateStats,
	"remote-candidate": rtcCandidateStats,
	"certificate":      {"fingerprint", "fingerprintAlgorithm", "base64Certificate", "issuerCertificateId"},
}

var rtcCandidateStats = []string{"transportId", "address", "port", "protocol", "candidateType", "priority",
	"url", "relayProtocol", "foundation", "relatedAddress", "relatedPort", "usernameFragment", "tcpType",
	"networkType"}

func cat(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// rtcStatsAllowed is rtcStatsMembers as sets.
var rtcStatsAllowed = func() map[string]map[string]bool {
	m := map[string]map[string]bool{}
	for t, ms := range rtcStatsMembers {
		s := map[string]bool{}
		for _, x := range ms {
			s[x] = true
		}
		m[t] = s
	}
	return m
}()

// rtcStatsReport is the host of RTCStatsReport objects.
type rtcStatsReport struct {
	ids  []string
	vals map[string]js.Value
}

// newStatsReport converts a core report (bounded by
// rtc.Limits.MaxStatsObjects).
func (w *Window) newStatsReport(r pc.Report) js.Value {
	max := 4096
	if st := w.rtcState(); st != nil && st.env.Limits.MaxStatsObjects > 0 {
		max = st.env.Limits.MaxStatsObjects
	}
	rep := &rtcStatsReport{vals: map[string]js.Value{}}
	hwOK := w.rtcExposeHardware()
	for i := range r.Stats {
		if len(rep.ids) >= max {
			break
		}
		s := &r.Stats[i]
		allowed := rtcStatsAllowed[s.Type]
		if allowed == nil || s.ID == "" || len(s.ID) > 1024 {
			continue
		}
		if _, dup := rep.vals[s.ID]; dup {
			continue
		}
		o := w.rt.NewObject()
		o.Set(w.rt, "id", Str(s.ID))
		o.Set(w.rt, "timestamp", Num(rtcStatsTime(s.Timestamp)))
		o.Set(w.rt, "type", Str(s.Type))
		keys := make([]string, 0, len(s.Fields))
		for k := range s.Fields {
			if allowed[k] && (hwOK || !rtcHardwareMembers[k]) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			if v, ok := w.rtcStatsValue(s.Fields[k]); ok {
				o.Set(w.rt, k, v)
			}
		}
		rep.ids = append(rep.ids, s.ID)
		rep.vals[s.ID] = o.Value()
	}
	return w.rt.NewHostObject(w.classes["RTCStatsReport"].JS, rep).Value()
}

// rtcHardwareMembers are shown only when "exposing hardware is allowed"
// (webrtc-stats): they name the codec implementation, a fingerprinting
// surface.
var rtcHardwareMembers = map[string]bool{"encoderImplementation": true, "decoderImplementation": true,
	"powerEfficientEncoder": true, "powerEfficientDecoder": true}

// rtcExposeHardware is webrtc-stats' "exposing hardware is allowed": the
// document was granted camera or microphone capture (Chromium's rule).
func (w *Window) rtcExposeHardware() bool {
	return w.permissionState("camera") == "granted" || w.permissionState("microphone") == "granted"
}

// rtcStatsTime is a DOMHighResTimeStamp relative to the Unix epoch.
func rtcStatsTime(t time.Time) float64 {
	if t.IsZero() {
		return 0
	}
	return float64(t.UnixMicro()) / 1000
}

func (w *Window) rtcStatsValue(v any) (js.Value, bool) {
	switch x := v.(type) {
	case string:
		if len(x) > 65536 {
			return js.Undefined, false
		}
		return Str(x), true
	case bool:
		return Bool(x), true
	case int:
		return Num(float64(x)), true
	case int32:
		return Num(float64(x)), true
	case int64:
		return Num(float64(x)), true
	case uint8:
		return Num(float64(x)), true
	case uint16:
		return Num(float64(x)), true
	case uint32:
		return Num(float64(x)), true
	case uint64:
		return Num(float64(x)), true
	case float32:
		return w.rtcStatsNum(float64(x))
	case float64:
		return w.rtcStatsNum(x)
	case time.Duration:
		return Num(x.Seconds()), true
	case time.Time:
		return Num(rtcStatsTime(x)), true
	case map[string]float64:
		o := w.rt.NewObject()
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for i, k := range keys {
			if i >= 64 {
				break
			}
			if n, ok := w.rtcStatsNum(x[k]); ok {
				o.Set(w.rt, k, n)
			}
		}
		return o.Value(), true
	}
	return js.Undefined, false
}

func (w *Window) rtcStatsNum(f float64) (js.Value, bool) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return js.Undefined, false
	}
	return Num(f), true
}

func (w *Window) installRTCStatsReport() {
	cl := w.DefineClass("RTCStatsReport", "", nil, 0)
	rh := func(c *Call) *rtcStatsReport { return HostAs[*rtcStatsReport](c) }
	cl.Getter("size", func(c *Call) js.Value { return Int(len(rh(c).ids)) })
	cl.Method("get", 1, func(c *Call) js.Value {
		if v, ok := rh(c).vals[c.Str(0)]; ok {
			return v
		}
		return js.Undefined
	})
	cl.Method("has", 1, func(c *Call) js.Value {
		_, ok := rh(c).vals[c.Str(0)]
		return Bool(ok)
	})
	cl.Method("forEach", 1, func(c *Call) js.Value {
		r := rh(c)
		fn := c.Arg(0)
		if !fn.IsCallable() {
			c.TypeError("Failed to execute 'forEach' on 'RTCStatsReport': The callback provided as parameter 1 is not a function.")
		}
		for _, id := range r.ids {
			c.Call(fn, c.Arg(1), r.vals[id], Str(id), c.This)
		}
		return js.Undefined
	})
	iter := func(kind int) Fn {
		return func(c *Call) js.Value {
			r := rh(c)
			vals := make([]js.Value, 0, len(r.ids))
			for _, id := range r.ids {
				switch kind {
				case 0:
					vals = append(vals, Str(id))
				case 1:
					vals = append(vals, r.vals[id])
				default:
					vals = append(vals, w.NewArray(Str(id), r.vals[id]))
				}
			}
			arr := w.rt.NewArray(vals...)
			fn, err := arr.Get(w.rt, "values")
			c.Check(err)
			return c.Call(fn, arr.Value())
		}
	}
	cl.Method("keys", 0, iter(0))
	cl.Method("values", 0, iter(1))
	cl.Method("entries", 0, iter(2))
	cl.Iterable("entries")
}
