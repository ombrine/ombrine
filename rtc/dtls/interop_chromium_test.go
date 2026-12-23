//go:build interop

// Interop with Chromium through the signal server's call.html (design d.2):
// a minimal ICE-lite peer written here answers Chromium's offer, runs our
// DTLS in the chosen role, unprotects Chromium's SRTP/SRTCP, reflects the
// media back under our own SSRCs (Chromium must decode it: SRTP protect
// interop), sends SRTCP NACKs (Chromium must retransmit: SRTCP protect
// interop) and an SCTP INIT through Seal (Chromium must answer with an
// INIT-ACK: DTLS application data both ways). Lab only:
//
//	go test -tags interop -run Chromium -v ./rtc/dtls
//
// CHROMIUM=path overrides /usr/bin/chromium; DTLS_RECORD_DIR=dir saves
// Chromium's handshake datagrams (for the recorded-hello unit tests).
package dtls

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"browser/internal/rtctest/signal"
	"browser/rtc/srtp"
)

func TestChromiumInterop(t *testing.T) {
	bin := os.Getenv("CHROMIUM")
	if bin == "" {
		bin = "/usr/bin/chromium"
	}
	if _, err := os.Stat(bin); err != nil {
		t.Skip("chromium not installed")
	}
	testCerts(t)
	for _, setup := range []string{"passive", "active"} {
		for _, srtpOrder := range [][]uint16{
			{srtp.AEAD_AES_128_GCM, srtp.AEAD_AES_256_GCM, srtp.AES128_CM_HMAC_SHA1_80},
			{srtp.AES128_CM_HMAC_SHA1_80},
			{srtp.AEAD_AES_256_GCM},
		} {
			name := fmt.Sprintf("setup-%s-%s", setup, srtp.ProfileName(srtpOrder[0]))
			t.Run(name, func(t *testing.T) { chromiumRun(t, bin, setup, srtpOrder, ecCert) })
		}
	}
	t.Run("setup-passive-rsa", func(t *testing.T) {
		chromiumRun(t, bin, "passive", []uint16{srtp.AES128_CM_HMAC_SHA1_80}, rsaCert)
	})
	t.Run("setup-active-rsa", func(t *testing.T) {
		chromiumRun(t, bin, "active", []uint16{srtp.AES128_CM_HMAC_SHA1_80}, rsaCert)
	})
}

type wsMsg struct {
	To   string          `json:"to,omitempty"`
	From string          `json:"from,omitempty"`
	Type string          `json:"type"`
	Self string          `json:"self,omitempty"`
	Data json.RawMessage `json:"data,omitempty"`
}

type mline struct {
	kind, mid string
	pt        string // chosen payload type
	codecLine []string
}

// parseOffer extracts what an ICE-lite answerer needs from Chromium's offer.
func parseOffer(sdp string) (ms []mline, fp string) {
	var cur *mline
	codec := map[string]string{} // pt -> rtpmap
	for _, ln := range strings.Split(strings.ReplaceAll(sdp, "\r\n", "\n"), "\n") {
		switch {
		case strings.HasPrefix(ln, "m="):
			f := strings.Fields(ln[2:])
			ms = append(ms, mline{kind: f[0]})
			cur = &ms[len(ms)-1]
			codec = map[string]string{}
		case strings.HasPrefix(ln, "a=mid:") && cur != nil:
			cur.mid = ln[6:]
		case strings.HasPrefix(ln, "a=fingerprint:sha-256 "):
			fp = ln[len("a=fingerprint:sha-256 "):]
		case strings.HasPrefix(ln, "a=rtpmap:") && cur != nil:
			f := strings.SplitN(ln[9:], " ", 2)
			codec[f[0]] = f[1]
			want := "opus/48000/2"
			if cur.kind == "video" {
				want = "VP8/90000"
			}
			if cur.pt == "" && strings.EqualFold(f[1], want) {
				cur.pt = f[0]
				cur.codecLine = append(cur.codecLine, "a=rtpmap:"+f[0]+" "+f[1])
			}
		case strings.HasPrefix(ln, "a=fmtp:") && cur != nil && cur.pt != "" && strings.HasPrefix(ln, "a=fmtp:"+cur.pt+" "):
			cur.codecLine = append(cur.codecLine, ln)
		}
	}
	return ms, fp
}

const (
	echoAudioSSRC = 0x1111
	echoVideoSSRC = 0x2222
)

func buildAnswer(ms []mline, ufrag, pwd, fp, setup string, port int) string {
	var b strings.Builder
	w := func(f string, a ...any) { fmt.Fprintf(&b, f+"\r\n", a...) }
	w("v=0")
	w("o=- 4611731400430051336 2 IN IP4 127.0.0.1")
	w("s=-")
	w("t=0 0")
	w("a=ice-lite")
	var mids []string
	for _, m := range ms {
		mids = append(mids, m.mid)
	}
	w("a=group:BUNDLE %s", strings.Join(mids, " "))
	w("a=msid-semantic: WMS echo")
	for _, m := range ms {
		switch m.kind {
		case "application":
			w("m=application 9 UDP/DTLS/SCTP webrtc-datachannel")
		default:
			w("m=%s 9 UDP/TLS/RTP/SAVPF %s", m.kind, m.pt)
		}
		w("c=IN IP4 0.0.0.0")
		w("a=mid:%s", m.mid)
		w("a=ice-ufrag:%s", ufrag)
		w("a=ice-pwd:%s", pwd)
		w("a=fingerprint:sha-256 %s", fp)
		w("a=setup:%s", setup)
		w("a=candidate:1 1 udp 2130706431 127.0.0.1 %d typ host", port)
		w("a=end-of-candidates")
		switch m.kind {
		case "application":
			w("a=sctp-port:5000")
			w("a=max-message-size:262144")
		default:
			ssrc := echoAudioSSRC
			if m.kind == "video" {
				ssrc = echoVideoSSRC
			}
			w("a=sendrecv")
			w("a=msid:echo %s-echo", m.kind)
			w("a=rtcp-mux")
			for _, l := range m.codecLine {
				w("%s", l)
			}
			if m.kind == "video" {
				w("a=rtcp-fb:%s nack", m.pt)
				w("a=rtcp-fb:%s nack pli", m.pt)
			}
			w("a=ssrc:%d cname:echo", ssrc)
			w("a=ssrc:%d msid:echo %s-echo", ssrc, m.kind)
		}
	}
	return b.String()
}

// Minimal STUN for an ICE-lite answerer (RFC 8489 binding success with
// MESSAGE-INTEGRITY and FINGERPRINT).
func stunResponse(req []byte, from *net.UDPAddr, ufrag, pwd string) ([]byte, bool) {
	if len(req) < 20 || binary.BigEndian.Uint16(req) != 0x0001 || binary.BigEndian.Uint32(req[4:]) != 0x2112a442 {
		return nil, false
	}
	// USERNAME must start with our ufrag; check MESSAGE-INTEGRITY.
	okUser, okMI := false, false
	for off := 20; off+4 <= len(req); {
		typ := binary.BigEndian.Uint16(req[off:])
		n := int(binary.BigEndian.Uint16(req[off+2:]))
		if off+4+n > len(req) {
			break
		}
		v := req[off+4 : off+4+n]
		switch typ {
		case 0x0006:
			okUser = strings.HasPrefix(string(v), ufrag+":")
		case 0x0008:
			m := append([]byte(nil), req[:off]...)
			binary.BigEndian.PutUint16(m[2:], uint16(off-20+24))
			mac := hmac.New(sha1.New, []byte(pwd))
			mac.Write(m)
			okMI = hmac.Equal(mac.Sum(nil), v)
		}
		off += 4 + (n+3)&^3
	}
	if !okUser || !okMI {
		return nil, false
	}
	resp := make([]byte, 20, 80)
	binary.BigEndian.PutUint16(resp, 0x0101)
	binary.BigEndian.PutUint32(resp[4:], 0x2112a442)
	copy(resp[8:20], req[8:20])
	ip := from.IP.To4()
	xa := []byte{0, 0x20, 0, 8, 0, 1, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint16(xa[6:], uint16(from.Port)^0x2112)
	for i := 0; i < 4; i++ {
		xa[8+i] = ip[i] ^ resp[4+i]
	}
	resp = append(resp, xa...)
	binary.BigEndian.PutUint16(resp[2:], uint16(len(resp)-20+24))
	mac := hmac.New(sha1.New, []byte(pwd))
	mac.Write(resp)
	resp = append(resp, 0, 0x08, 0, 20)
	resp = mac.Sum(resp)
	binary.BigEndian.PutUint16(resp[2:], uint16(len(resp)-20+8))
	crc := crc32.ChecksumIEEE(resp) ^ 0x5354554e
	resp = append(resp, 0x80, 0x28, 0, 4, byte(crc>>24), byte(crc>>16), byte(crc>>8), byte(crc))
	return resp, true
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)[:n]
}

// sctpInit builds an SCTP INIT packet (RFC 9260 section 3.3.2) with the
// CRC32c checksum, sent over our DTLS to provoke an INIT-ACK.
func sctpInit() []byte {
	p := make([]byte, 12+20)
	binary.BigEndian.PutUint16(p[0:], 5000)
	binary.BigEndian.PutUint16(p[2:], 5000)
	c := p[12:]
	c[0] = 1 // INIT
	binary.BigEndian.PutUint16(c[2:], 20)
	binary.BigEndian.PutUint32(c[4:], 0x1234abcd) // initiate tag
	binary.BigEndian.PutUint32(c[8:], 131072)     // a_rwnd
	binary.BigEndian.PutUint16(c[12:], 1024)      // outbound streams
	binary.BigEndian.PutUint16(c[14:], 1024)      // inbound streams
	binary.BigEndian.PutUint32(c[16:], 0x55aa)    // initial TSN
	sum := crc32.Checksum(p, crc32.MakeTable(crc32.Castagnoli))
	binary.LittleEndian.PutUint32(p[8:], sum)
	return p
}

type interopStats struct {
	stun, dtlsIn, rtp, rtcp, rtpAuthFail, rtcpAuthFail, reflected, nacks int
	rtpReplays, initResent                                               int
	chunks                                                               []string
	ssrcs                                                                map[uint32]int
	pts                                                                  map[uint8]int
	appRecords                                                           int
	initAck                                                              bool
	retransmitted                                                        int
}

func chromiumRun(t *testing.T, bin, setup string, profiles []uint16, cert *Certificate) {
	srv := signal.New(signal.Config{})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: srv.Handler()}
	go hs.Serve(ln)
	defer hs.Close()
	base := "http://" + ln.Addr().String()
	room := "dtls" + randHex(6)

	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	port := udp.LocalAddr().(*net.UDPAddr).Port
	ufrag, pwd := randHex(8), randHex(24)
	ourFP, _ := Fingerprint(cert.DER, "sha-256")

	ws, err := websocket.Dial("ws://"+ln.Addr().String()+"/ws?room="+room+"&peer=zgo", "", base)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	ud := t.TempDir()
	cmd := exec.CommandContext(ctx, bin, "--headless=new", "--user-data-dir="+ud,
		"--use-fake-device-for-media-stream", "--use-fake-ui-for-media-stream", "--allow-loopback-in-peer-connection",
		"--disable-features=WebRtcHideLocalIpsWithMdns", "--autoplay-policy=no-user-gesture-required",
		"--no-first-run", "--disable-gpu", "--no-sandbox",
		base+"/call.html?room="+room+"&peer=alice&fake=1&report=1&codec=VP8")
	var clog bytes.Buffer
	cmd.Stdout, cmd.Stderr = &clog, &clog
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); cmd.Wait() }()

	// Signaling: wait for the offer.
	var offer string
	ws.SetDeadline(time.Now().Add(30 * time.Second))
	for offer == "" {
		var raw string
		if err := websocket.Message.Receive(ws, &raw); err != nil {
			t.Fatalf("signaling: %v\n%s", err, clog.String())
		}
		var m wsMsg
		json.Unmarshal([]byte(raw), &m)
		if m.Type == "description" {
			var d struct{ Type, SDP string }
			json.Unmarshal(m.Data, &d)
			if d.Type == "offer" {
				offer = d.SDP
			}
		}
	}
	ms, theirFP := parseOffer(offer)
	if theirFP == "" || len(ms) == 0 {
		t.Fatalf("offer without fingerprint/m-lines:\n%s", offer)
	}
	answer := buildAnswer(ms, ufrag, pwd, ourFP, setup, port)
	data, _ := json.Marshal(map[string]string{"type": "answer", "sdp": answer})
	out, _ := json.Marshal(wsMsg{To: "alice", Type: "description", Data: data})
	if err := websocket.Message.Send(ws, string(out)); err != nil {
		t.Fatal(err)
	}
	go func() { // drain trickled candidates
		for {
			var raw string
			if websocket.Message.Receive(ws, &raw) != nil {
				return
			}
		}
	}()

	role := Server
	if setup == "active" {
		role = Client
	}
	conn := New(Config{Role: role, Certificate: cert, SRTPProfiles: profiles,
		VerifyPeer: func(der []byte) error { return VerifyFingerprint(der, "sha-256", theirFP) }})
	var peer *net.UDPAddr
	var sess *srtp.Session
	st := interopStats{ssrcs: map[uint32]int{}, pts: map[uint8]int{}}
	recordDir := os.Getenv("DTLS_RECORD_DIR")
	var recorded [][]byte
	var videoSeqs []uint16
	var videoSSRC uint32
	seenSeq := map[uint16]int{}
	echoSeq := map[uint32]uint16{}
	sentInit := false
	var lastNack, lastSR time.Time
	var echoOut [][]byte

	send := func(b []byte) {
		if peer != nil {
			udp.WriteToUDP(b, peer)
		}
	}
	flush := func() time.Time {
		o, next := conn.Poll(time.Now())
		for _, d := range o {
			send(d)
		}
		return next
	}
	started := false
	buf := make([]byte, 65536)
	end := time.Now().Add(25 * time.Second)
	connectedAt := time.Time{}
	for time.Now().Before(end) {
		if conn.State() == StateFailed {
			t.Fatalf("DTLS failed: %v", conn.Err())
		}
		if !connectedAt.IsZero() && time.Since(connectedAt) > 12*time.Second {
			break
		}
		next := flush()
		dl := time.Now().Add(50 * time.Millisecond)
		if !next.IsZero() && next.Before(dl) {
			dl = next
		}
		udp.SetReadDeadline(dl)
		n, from, err := udp.ReadFromUDP(buf)
		now := time.Now()
		if sess != nil {
			// Periodic SRTCP: NACK the last few video packets (Chromium must
			// retransmit) and a sender report for our echoed audio.
			if now.Sub(lastNack) > 500*time.Millisecond && len(videoSeqs) > 5 && videoSSRC != 0 {
				lastNack = now
				s := videoSeqs[len(videoSeqs)-3]
				nack := []byte{0x81, 205, 0, 3, 0, 0, 0, 0x01, 0, 0, 0, 0, byte(s >> 8), byte(s), 0, 0}
				binary.BigEndian.PutUint32(nack[4:], echoVideoSSRC)
				binary.BigEndian.PutUint32(nack[8:], videoSSRC)
				if e, err := sess.ProtectRTCP(nil, nack); err == nil {
					send(e)
					st.nacks++
				}
			}
			if now.Sub(lastSR) > time.Second {
				lastSR = now
				rr := []byte{0x80, 201, 0, 1, 0, 0, 0x11, 0x11}
				if e, err := sess.ProtectRTCP(nil, rr); err == nil {
					send(e)
				}
			}
			for _, e := range echoOut {
				send(e)
			}
			echoOut = echoOut[:0]
		}
		if err != nil {
			continue
		}
		pkt := append([]byte(nil), buf[:n]...)
		switch b := pkt[0]; {
		case b < 4: // STUN
			if resp, ok := stunResponse(pkt, from, ufrag, pwd); ok {
				st.stun++
				udp.WriteToUDP(resp, from)
				if peer == nil {
					peer = from
				}
				if !started {
					started = true
					conn.Start(now)
				}
			}
		case b >= 20 && b <= 63: // DTLS
			if peer == nil || !from.IP.Equal(peer.IP) || from.Port != peer.Port {
				continue
			}
			st.dtlsIn++
			if conn.State() == StateHandshaking && recordDir != "" {
				recorded = append(recorded, append([]byte(nil), pkt...))
			}
			if !started {
				started = true
				conn.Start(now)
			}
			app, err := conn.HandlePacket(now, pkt)
			if err != nil {
				t.Fatalf("HandlePacket: %v", err)
			}
			for _, a := range app {
				st.appRecords++
				if len(a) >= 16 {
					st.chunks = append(st.chunks, fmt.Sprintf("%d@%dms", a[12], time.Since(connectedAt).Milliseconds()))
					if a[12] == 2 {
						st.initAck = true
					}
					// Our first INIT can beat Chromium's SCTP transport start
					// (it right follows our Finished when we are the server):
					// answer each of its INITs with ours again.
					if a[12] == 1 && !st.initAck && st.initResent < 3 {
						st.initResent++
						if d, err := conn.Seal(sctpInit()); err == nil {
							send(d)
						}
					}
				}
			}
			if conn.State() == StateConnected && sess == nil {
				connectedAt = now
				lk, ls, rk, rs, err := conn.SRTPKeyingMaterial()
				if err != nil {
					t.Fatal(err)
				}
				if sess, err = srtp.NewSession(conn.SRTPProfile(), lk, ls, rk, rs, srtp.Limits{}); err != nil {
					t.Fatal(err)
				}
				t.Logf("DTLS connected as %v in %d datagrams: %s, SRTP %s, EMS %v",
					role, st.dtlsIn, SuiteName(conn.CipherSuite()), srtp.ProfileName(conn.SRTPProfile()), conn.ExtendedMasterSecret())
			}
			if conn.State() == StateConnected && !sentInit {
				sentInit = true
				d, err := conn.Seal(sctpInit())
				if err != nil {
					t.Fatal(err)
				}
				send(d)
			}
		case b >= 128 && b <= 191 && sess != nil:
			if n >= 2 && pkt[1] >= 192 && pkt[1] <= 223 { // RTCP (RFC 5761)
				if _, err := sess.UnprotectRTCP(nil, pkt); err != nil {
					st.rtcpAuthFail++
				} else {
					st.rtcp++
				}
				continue
			}
			p, err := sess.UnprotectRTP(nil, pkt)
			if errors.Is(err, srtp.ErrReplay) {
				st.rtpReplays++ // retransmissions (no RTX negotiated) of packets we have
				continue
			}
			if err != nil {
				st.rtpAuthFail++
				continue
			}
			st.rtp++
			ssrc := binary.BigEndian.Uint32(p[8:])
			pt := p[1] & 0x7f
			seq := binary.BigEndian.Uint16(p[2:])
			st.ssrcs[ssrc]++
			st.pts[pt]++
			kind := ""
			for _, m := range ms {
				if m.pt == fmt.Sprint(pt) {
					kind = m.kind
				}
			}
			if kind == "video" {
				videoSSRC = ssrc
				seenSeq[seq]++
				if seenSeq[seq] == 2 {
					st.retransmitted++
				}
				videoSeqs = append(videoSeqs, seq)
				if len(videoSeqs) > 64 {
					videoSeqs = videoSeqs[1:]
				}
			}
			// Reflect under our SSRC with our own sequence numbers.
			echo := echoAudioSSRC
			if kind == "video" {
				echo = echoVideoSSRC
			}
			if kind != "" && seenSeq[seq] < 2 {
				q := append([]byte(nil), p...)
				binary.BigEndian.PutUint32(q[8:], uint32(echo))
				es := echoSeq[uint32(echo)]
				echoSeq[uint32(echo)] = es + 1
				binary.BigEndian.PutUint16(q[2:], es)
				if e, err := sess.ProtectRTP(nil, q); err == nil {
					echoOut = append(echoOut, e)
					st.reflected++
				}
			}
		}
	}
	if conn.State() != StateConnected {
		t.Fatalf("not connected: %v (%v), stun %d, dtls in %d\n%s", conn.State(), conn.Err(), st.stun, st.dtlsIn, tail(clog.String(), 2000))
	}
	if recordDir != "" && len(recorded) > 0 {
		os.MkdirAll(recordDir, 0o755)
		var blob []byte
		for _, r := range recorded {
			blob = binary.BigEndian.AppendUint16(blob, uint16(len(r)))
			blob = append(blob, r...)
		}
		f := filepath.Join(recordDir, fmt.Sprintf("chromium-%s-%s.bin", setup, randHex(4)))
		os.WriteFile(f, blob, 0o644)
		t.Logf("recorded %d handshake datagrams to %s", len(recorded), f)
	}
	// Chromium's view, from the page report.
	resp, err := http.Get(base + "/report?room=" + room)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var rep map[string]struct {
		Conns map[string]struct {
			ConnectionState string `json:"connectionState"`
			Totals          struct {
				Inbound  map[string]map[string]any `json:"inbound"`
				Outbound map[string]map[string]any `json:"outbound"`
			} `json:"totals"`
			Audio map[string]any `json:"audio"`
		} `json:"conns"`
	}
	json.Unmarshal(body, &rep)
	c := rep["alice"].Conns["zgo"]
	num := func(m map[string]any, k string) float64 { f, _ := m[k].(float64); return f }
	inAudio := c.Totals.Inbound[fmt.Sprintf("audio:%d", echoAudioSSRC)]
	inVideo := c.Totals.Inbound[fmt.Sprintf("video:%d", echoVideoSSRC)]
	var rtx float64
	for _, o := range c.Totals.Outbound {
		if o["kind"] == "video" {
			rtx += num(o, "retransmittedPackets")
		}
	}
	t.Logf("ours: stun %d, rtp %d (auth fail %d, replays %d), rtcp %d (auth fail %d), ssrcs %v, pts %v, reflected %d, nacks %d, app records %d (SCTP chunks %v), INIT-ACK %v",
		st.stun, st.rtp, st.rtpAuthFail, st.rtpReplays, st.rtcp, st.rtcpAuthFail, st.ssrcs, st.pts, st.reflected, st.nacks, st.appRecords, st.chunks, st.initAck)
	t.Logf("chromium: %s, echoed audio packets %v, echoed video frames decoded %v, video retransmissions %v, audio check %v",
		c.ConnectionState, num(inAudio, "packets"), num(inVideo, "framesDecoded"), rtx, c.Audio)
	if c.ConnectionState != "connected" {
		t.Errorf("chromium connectionState %q", c.ConnectionState)
	}
	if st.rtp < 100 || st.rtpAuthFail > 0 || st.rtcp == 0 || st.rtcpAuthFail > 0 {
		t.Errorf("SRTP from Chromium: %d ok / %d failed, SRTCP %d / %d", st.rtp, st.rtpAuthFail, st.rtcp, st.rtcpAuthFail)
	}
	if num(inAudio, "packets") < 50 || num(inVideo, "framesDecoded") < 10 {
		t.Errorf("Chromium did not take our SRTP: audio packets %v, video frames %v", num(inAudio, "packets"), num(inVideo, "framesDecoded"))
	}
	if rtx == 0 && st.retransmitted == 0 {
		t.Errorf("no retransmission after %d SRTCP NACKs", st.nacks)
	}
	if !st.initAck {
		t.Errorf("no SCTP INIT-ACK through DTLS (%d application records)", st.appRecords)
	}
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}
