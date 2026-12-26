package pc

import (
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"browser/media/mstream"
	"browser/rtc/dtls"
	"browser/rtc/ice"
)

// collectStats builds an RTCStatsReport (transport loop, so the media,
// ICE, DTLS and SCTP state read here is not changing underneath). A
// selector (*Sender or *Receiver) limits the RTP stream stats to that
// sender or receiver; the transport, candidate and codec objects they
// reference are always included (W3C webrtc-stats "stats selection
// algorithm"). The report holds at most Limits.MaxStatsObjects entries.
func (p *PeerConnection) collectStats(selector any) Report {
	now := p.env.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	b := statsBuilder{now: now, max: p.limits.MaxStatsObjects}
	if b.max <= 0 {
		b.max = 4096
	}
	sel := func(t *Transceiver, sender bool) bool {
		switch s := selector.(type) {
		case *Sender:
			return sender && s.t == t
		case *Receiver:
			return !sender && s.t == t
		}
		return true
	}
	if selector == nil {
		dcs := map[string]any{
			"dataChannelsOpened": int(p.dcOpened) + countDC(p.dataChannels, "open") + countDC(p.dataChannels, "closing") + countDC(p.dataChannels, "closed"),
			"dataChannelsClosed": int(p.dcClosed) + countDC(p.dataChannels, "closed"),
		}
		b.add("P", "peer-connection", dcs)
	}
	tc := p.tc
	if tc == nil {
		return b.r
	}
	if p.cert != nil {
		b.add("CF_local", "certificate", map[string]any{
			"fingerprint":          strings.ToLower(p.fingerprint),
			"fingerprintAlgorithm": "sha-256",
			"base64Certificate":    base64.StdEncoding.EncodeToString(p.cert.DER),
		})
	}
	if tc.sec != nil {
		tc.sec.stats(&b)
	} else {
		tf := map[string]any{"dtlsState": tc.dtlsStateName(), "iceState": p.iceConn}
		if p.cert != nil {
			tf["localCertificateId"] = "CF_local"
		}
		b.add("T01", "transport", tf)
	}
	codecs := map[string]bool{}
	codecID := func(dir string, c negCodec, t *Transceiver) string {
		id := fmt.Sprintf("C%s%d", dir, c.PT)
		if !codecs[id] {
			codecs[id] = true
			f := map[string]any{"payloadType": int(c.PT), "transportId": "T01",
				"mimeType": c.desc.Kind.String() + "/" + c.desc.SDPName, "clockRate": c.desc.ClockRate}
			if c.desc.Channels > 0 {
				f["channels"] = c.desc.Channels
			}
			if c.Fmtp != "" {
				f["sdpFmtpLine"] = c.Fmtp
			}
			b.add(id, "codec", f)
		}
		return id
	}
	for _, t := range p.transceivers {
		var layers []*sendStream
		if ss := tc.sends[t.sender]; ss != nil && sel(t, true) {
			layers = ss.all()
		}
		for _, ss := range layers {
			f := map[string]any{
				"ssrc": ss.ssrc, "kind": ss.kind.String(), "transportId": "T01", "mid": ss.mid,
				"codecId":     codecID("O", ss.codec, t),
				"packetsSent": ss.packetsSent, "bytesSent": ss.bytesSent,
				"retransmittedPacketsSent": ss.retransmittedPackets, "retransmittedBytesSent": ss.retransmittedBytes,
				"nackCount": ss.nackCount, "active": true,
			}
			if ss.rtxSSRC != 0 && ss.codec.RTXPT != 0 {
				f["rtxSsrc"] = ss.rtxSSRC
			}
			if t.sender.track != nil {
				f["mediaSourceId"] = "S" + t.sender.track.ID()
			}
			if ss.layered || ss.rid != "" {
				f["encodingIndex"] = ss.encIdx
				f["active"] = t.sender.layerActive(ss.encIdx, ss.rid)
			}
			if ss.rid != "" {
				f["rid"] = ss.rid
			}
			if v, ok := ss.pipe.(*videoPipeline); ok {
				if w, h := v.frameSize(); w > 0 {
					f["frameWidth"], f["frameHeight"] = w, h
				}
				if b := v.targetBps(); b > 0 {
					f["targetBitrate"] = float64(b)
				}
				if im := v.impl.Load(); im != nil {
					f["encoderImplementation"], f["powerEfficientEncoder"] = im.name, im.hardware
				}
				f["totalEncodeTime"] = float64(v.encodeNanos.Load()) / 1e9
				if v.bwLimited.Load() {
					f["qualityLimitationReason"] = "bandwidth"
				} else {
					f["qualityLimitationReason"] = "none"
				}
			}
			if ss.kind == mstream.Video {
				f["framesEncoded"], f["keyFramesEncoded"] = ss.framesEncoded, ss.keyFramesEncoded
				f["pliCount"], f["firCount"] = ss.pliCount, ss.firCount
			}
			if ss.rr.count > 0 {
				f["remoteId"] = fmt.Sprintf("RI%d", ss.ssrc)
			}
			id := fmt.Sprintf("OT%d", ss.ssrc)
			b.add(id, "outbound-rtp", f)
			if t.sender.track != nil {
				b.add("S"+t.sender.track.ID(), "media-source", map[string]any{
					"kind": ss.kind.String(), "trackIdentifier": t.sender.track.ID()})
			}
			if ss.rr.count > 0 {
				rf := map[string]any{"ssrc": ss.ssrc, "kind": ss.kind.String(), "transportId": "T01",
					"codecId": codecID("O", ss.codec, t), "localId": id,
					"packetsLost": ss.rr.totalLost, "fractionLost": float64(ss.rr.fraction) / 256,
					"jitter":                    float64(ss.rr.jitter) / float64(ss.codec.desc.ClockRate),
					"roundTripTimeMeasurements": ss.rr.rttCount}
				if ss.rr.rttCount > 0 {
					rf["roundTripTime"] = ss.rr.rtt.Seconds()
					rf["totalRoundTripTime"] = ss.rr.rttTotal.Seconds()
				}
				b.add(fmt.Sprintf("RI%d", ss.ssrc), "remote-inbound-rtp", rf)
			}
		}
		rx := tc.rx[t]
		if rx == nil || !sel(t, false) || !rx.stats.started {
			continue
		}
		st := &rx.stats
		f := map[string]any{
			"ssrc": rx.ssrc, "kind": rx.kind.String(), "transportId": "T01", "mid": t.mid,
			"trackIdentifier": t.receiver.track.ID(),
			"packetsReceived": st.received, "packetsLost": st.lost(), "bytesReceived": st.bytes,
			"lastPacketReceivedTimestamp": float64(st.lastPacket.UnixNano()) / 1e6,
		}
		if c, ok := rx.codecs[rx.lastPT]; ok {
			f["codecId"] = codecID("I", c, t)
			if c.desc.ClockRate > 0 {
				f["jitter"] = st.jitter / float64(c.desc.ClockRate)
			}
		}
		if rx.neteq != nil {
			n := rx.neteq.Stats()
			f["concealedSamples"], f["totalSamplesReceived"] = n.ConcealedSamples, n.TotalSamples
			f["silentConcealedSamples"], f["concealmentEvents"] = n.SilentConcealedSamples, n.ConcealmentEvents
			f["insertedSamplesForDeceleration"], f["removedSamplesForAcceleration"] = n.InsertedSamples, n.RemovedSamples
			f["packetsDiscarded"], f["fecPacketsReceived"] = n.PacketsDiscarded, uint64(0)
			f["jitterBufferDelay"], f["jitterBufferEmittedCount"] = n.JitterBufferDelay.Seconds(), n.JitterBufferEmittedCount
			f["jitterBufferTargetDelay"] = n.TargetDelay.Seconds() * float64(n.JitterBufferEmittedCount)
			f["audioLevel"], f["totalAudioEnergy"] = n.AudioLevel, n.TotalAudioEnergy
			f["totalSamplesDuration"] = n.TotalSamplesDuration.Seconds()
		}
		if rx.vjb != nil {
			v := rx.vjb.Stats()
			f["framesReceived"], f["framesDropped"] = v.FramesReceived, v.FramesDropped
			f["nackCount"], f["pliCount"], f["firCount"] = v.NackCount, v.PliCount, v.FirCount
			f["freezeCount"], f["totalFreezesDuration"] = v.FreezeCount, v.TotalFreezesDuration.Seconds()
			f["jitterBufferDelay"], f["jitterBufferEmittedCount"] = v.JitterBufferDelay.Seconds(), v.JitterBufferEmittedCount
			f["retransmittedPacketsReceived"] = v.PacketsRetransmitted
		}
		if d := rx.dec; d != nil {
			f["framesDecoded"], f["keyFramesDecoded"] = d.framesDecoded.Load(), d.keyFramesDecoded.Load()
			f["totalDecodeTime"] = float64(d.decodeNanos.Load()) / 1e9
			if im := d.impl.Load(); im != nil {
				f["decoderImplementation"], f["powerEfficientDecoder"] = im.name, im.hardware
			}
			if w, h := d.lastSize.Load(), uint64(0); w != 0 {
				w, h = w>>32, w&0xffffffff
				f["frameWidth"], f["frameHeight"] = w, h
			}
		}
		if rx.srCount > 0 {
			f["remoteId"] = fmt.Sprintf("RO%d", rx.ssrc)
		}
		b.add(fmt.Sprintf("IT%d", rx.ssrc), "inbound-rtp", f)
		if rx.srCount > 0 {
			b.add(fmt.Sprintf("RO%d", rx.ssrc), "remote-outbound-rtp", map[string]any{
				"ssrc": rx.ssrc, "kind": rx.kind.String(), "transportId": "T01", "localId": fmt.Sprintf("IT%d", rx.ssrc),
				"packetsSent": rx.srPackets, "bytesSent": rx.srOctets, "reportsSent": rx.srCount,
				"remoteTimestamp": float64(ntpToTime(rx.srNTP).UnixNano()) / 1e6})
		}
	}
	if selector == nil {
		for _, d := range p.dataChannels {
			d.mu.Lock()
			f := map[string]any{"label": d.init.Label, "protocol": d.init.Protocol, "state": d.state,
				"messagesSent": d.msgsSent, "bytesSent": d.bytesSent,
				"messagesReceived": d.msgsRecv, "bytesReceived": d.bytesRecv}
			if d.id >= 0 {
				f["dataChannelIdentifier"] = d.id
			}
			id := fmt.Sprintf("D%p", d)
			d.mu.Unlock()
			b.add(id, "data-channel", f)
		}
	}
	return b.r
}

type statsBuilder struct {
	now time.Time
	max int
	r   Report
}

func (b *statsBuilder) add(id, typ string, f map[string]any) {
	if len(b.r.Stats) >= b.max {
		return
	}
	b.r.Stats = append(b.r.Stats, Stats{ID: id, Type: typ, Timestamp: b.now, Fields: f})
}

func countDC(dcs []*DataChannel, state string) int {
	n := 0
	for _, d := range dcs {
		if d.ReadyState() == state {
			n++
		}
	}
	return n
}

// dtlsStateName is the RTCDtlsTransportState for test transports.
func (tc *transportController) dtlsStateName() string {
	if tc.tr == nil {
		return "new"
	}
	switch tc.tr.State() {
	case TransportConnected:
		return "connected"
	case TransportFailed:
		return "failed"
	case TransportClosed:
		return "closed"
	case TransportConnecting:
		return "connecting"
	}
	return "new"
}

// stats adds the transport, candidate-pair and candidate objects.
func (st *secureTransport) stats(b *statsBuilder) {
	f := map[string]any{"iceState": st.p.iceConn, "dtlsState": "new",
		"selectedCandidatePairChanges": st.pairChanges}
	if st.p.cert != nil {
		f["localCertificateId"] = "CF_local"
	}
	if c := st.conn; c != nil {
		f["dtlsState"] = dtlsStateName(c.State())
		if c.State() == dtls.StateConnected {
			f["tlsVersion"] = "FEFD"
			f["dtlsCipher"] = cipherName(c.CipherSuite())
			f["srtpCipher"] = srtpName(c.SRTPProfile())
		}
		f["dtlsRole"] = map[bool]string{true: "client", false: "server"}[st.dtlsClient]
		if der := c.PeerCertificate(); len(der) > 0 {
			if fp, err := dtls.Fingerprint(der, "sha-256"); err == nil {
				b.add("CF_remote", "certificate", map[string]any{
					"fingerprint":          strings.ToLower(fp),
					"fingerprintAlgorithm": "sha-256",
					"base64Certificate":    base64.StdEncoding.EncodeToString(der),
				})
				f["remoteCertificateId"] = "CF_remote"
			}
		}
	}
	var ist ice.Stats
	if st.agent != nil {
		ist = st.agent.Stats()
		f["iceRole"] = map[bool]string{true: "controlling", false: "unknown"}[ist.Controlling]
		if !ist.Controlling {
			f["iceRole"] = "controlled"
		}
		f["iceLocalUsernameFragment"] = st.p.ufrag
	}
	var sent, recv, pktsSent, pktsRecv uint64
	for _, ps := range ist.Pairs {
		sent += ps.BytesSent
		recv += ps.BytesReceived
		pktsSent += ps.PacketsSent
		pktsRecv += ps.PacketsReceived
	}
	f["bytesSent"], f["bytesReceived"] = sent, recv
	f["packetsSent"], f["packetsReceived"] = pktsSent, pktsRecv
	if ist.Selected >= 0 && ist.Selected < len(ist.Pairs) {
		f["selectedCandidatePairId"] = pairID(ist.Pairs[ist.Selected])
	}
	b.add("T01", "transport", f)
	seen := map[string]bool{}
	cand := func(prefix string, c ice.Candidate, typ string) string {
		id := prefix + c.Foundation + fmt.Sprintf("_%d_%s", c.Priority, c.Protocol)
		if seen[id] {
			return id
		}
		seen[id] = true
		cf := map[string]any{"transportId": "T01", "candidateType": c.Type.String(), "protocol": c.Protocol,
			"priority": c.Priority, "foundation": c.Foundation}
		if c.Host != "" {
			cf["address"] = c.Host
		} else if c.Addr.IsValid() {
			cf["address"] = c.Addr.Addr().String()
		}
		if c.Addr.IsValid() {
			cf["port"] = c.Addr.Port()
		}
		if c.RelayProtocol != "" {
			cf["relayProtocol"] = c.RelayProtocol
		}
		if c.URL != "" {
			cf["url"] = c.URL
		}
		if c.TCPType != "" {
			cf["tcpType"] = c.TCPType
		}
		b.add(id, typ, cf)
		return id
	}
	for _, c := range ist.Local {
		cand("I", c, "local-candidate")
	}
	for _, c := range ist.Remote {
		cand("R", c, "remote-candidate")
	}
	for i, ps := range ist.Pairs {
		pf := map[string]any{"transportId": "T01",
			"localCandidateId":  cand("I", ps.Local, "local-candidate"),
			"remoteCandidateId": cand("R", ps.Remote, "remote-candidate"),
			"state":             ps.State, "nominated": ps.Nominated, "priority": ps.Priority,
			"bytesSent": ps.BytesSent, "bytesReceived": ps.BytesReceived,
			"packetsSent": ps.PacketsSent, "packetsReceived": ps.PacketsReceived,
			"requestsSent": ps.RequestsSent, "responsesReceived": ps.ResponsesRecv,
			"requestsReceived": ps.RequestsReceived, "responsesSent": ps.ResponsesSent,
			"consentRequestsSent": ps.ConsentRequestsSent}
		if ps.RTTMeasured {
			// present from the first timed response on, 0 included
			// (loopback on coarse clocks)
			pf["currentRoundTripTime"] = ps.CurrentRTT.Seconds()
			pf["totalRoundTripTime"] = ps.TotalRTT.Seconds()
		}
		if !ps.LastPacketSent.IsZero() {
			pf["lastPacketSentTimestamp"] = float64(ps.LastPacketSent.UnixNano()) / 1e6
		}
		if !ps.LastPacketRcv.IsZero() {
			pf["lastPacketReceivedTimestamp"] = float64(ps.LastPacketRcv.UnixNano()) / 1e6
		}
		if i == ist.Selected {
			pf["selected"] = true
			if bps := st.tc.ccEstimate(); bps > 0 {
				pf["availableOutgoingBitrate"] = float64(bps)
			}
		}
		b.add(pairID(ps), "candidate-pair", pf)
	}
}

func pairID(ps ice.PairStats) string {
	return fmt.Sprintf("CP%s_%d_%s_%d", ps.Local.Foundation, ps.Local.Priority, ps.Remote.Foundation, ps.Remote.Priority)
}

func dtlsStateName(s dtls.State) string {
	switch s {
	case dtls.StateConnected:
		return "connected"
	case dtls.StateFailed:
		return "failed"
	case dtls.StateClosed:
		return "closed"
	case dtls.StateNew:
		return "new"
	}
	return "connecting"
}

func cipherName(s uint16) string {
	switch s {
	case 0xC02B:
		return "TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256"
	case 0xC02C:
		return "TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384"
	case 0xC02F:
		return "TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256"
	case 0xC030:
		return "TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384"
	case 0xCCA9:
		return "TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256"
	case 0xCCA8:
		return "TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256"
	}
	return fmt.Sprintf("0x%04X", s)
}

func srtpName(p uint16) string {
	switch p {
	case 0x0001:
		return "AES_CM_128_HMAC_SHA1_80"
	case 0x0002:
		return "AES_CM_128_HMAC_SHA1_32"
	case 0x0007:
		return "AEAD_AES_128_GCM"
	case 0x0008:
		return "AEAD_AES_256_GCM"
	}
	return fmt.Sprintf("0x%04X", p)
}

// ntpToTime converts a 64-bit NTP timestamp.
func ntpToTime(n uint64) time.Time {
	const ntpEpochOffset = 2208988800
	sec := int64(n>>32) - ntpEpochOffset
	nsec := int64((n & 0xffffffff) * 1e9 >> 32)
	return time.Unix(sec, nsec)
}
