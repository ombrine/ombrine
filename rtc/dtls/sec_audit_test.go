package dtls

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

func secPut24(b []byte, v uint32) {
	b[0] = byte(v >> 16)
	b[1] = byte(v >> 8)
	b[2] = byte(v)
}

func secPut48(b []byte, v uint64) {
	b[0] = byte(v >> 40)
	b[1] = byte(v >> 32)
	b[2] = byte(v >> 24)
	b[3] = byte(v >> 16)
	b[4] = byte(v >> 8)
	b[5] = byte(v)
}

// TestSecClientHandlePacketBeforeStart verifies that a DTLS client receiving
// a packet before Start() drops it rather than calling begin() with an
// all-zero client_random and suppressing ClientHello.
func TestSecClientHandlePacketBeforeStart(t *testing.T) {
	testCerts(t)
	now := time.Unix(1000, 0)
	cli := New(Config{
		Role:         Client,
		Certificate:  ecCert,
		SRTPProfiles: allSRTP,
		VerifyPeer:   fpCheck(ecCert2),
	})
	if _, err := cli.HandlePacket(now, []byte{ctHandshake, 0xfe, 0xfd}); err != nil {
		t.Fatalf("HandlePacket before Start returned error: %v", err)
	}
	if cli.State() != StateNew {
		t.Fatalf("client transitioned out of StateNew before Start(): state=%v", cli.State())
	}
	cli.Start(now)
	out, _ := cli.Poll(now)
	if len(out) == 0 {
		t.Fatalf("client emitted no ClientHello after Start() following early packet")
	}
	var zero [32]byte
	if bytes.Equal(cli.cr[:], zero[:]) {
		t.Fatalf("client_random is all zeros after Start()")
	}
}

// TestSecEpoch0ReplayWindowNotBrickable verifies that a single spoofed or
// malformed epoch-0 record with a high sequence number cannot poison the
// replay window and brick subsequent legitimate handshake packets.
func TestSecEpoch0ReplayWindowNotBrickable(t *testing.T) {
	testCerts(t)
	now := time.Unix(1000, 0)
	cli := New(Config{Role: Client, Certificate: ecCert, SRTPProfiles: allSRTP, VerifyPeer: fpCheck(ecCert2)})
	srv := New(Config{Role: Server, Certificate: ecCert2, SRTPProfiles: allSRTP, VerifyPeer: fpCheck(ecCert)})

	// Inject a single 13-byte malformed epoch-0 record with seq = 2^48 - 1.
	spoof := make([]byte, recordHeaderLen)
	spoof[0] = 99 // invalid content type
	binary.BigEndian.PutUint16(spoof[1:], versionDTLS12)
	binary.BigEndian.PutUint16(spoof[3:], 0)
	secPut48(spoof[5:], (1<<48)-1)
	binary.BigEndian.PutUint16(spoof[11:], 0)
	if _, err := srv.HandlePacket(now, spoof); err != nil {
		t.Fatalf("server failed on malformed epoch-0 packet: %v", err)
	}

	// Now run a normal handshake between cli and srv; it must complete.
	cli.Start(now)
	for step := 0; step < 32 && (cli.State() != StateConnected || srv.State() != StateConnected); step++ {
		now = now.Add(5 * time.Millisecond)
		if out, _ := cli.Poll(now); len(out) > 0 {
			for _, d := range out {
				cp := append([]byte(nil), d...)
				if _, err := srv.HandlePacket(now, cp); err != nil {
					t.Fatalf("srv HandlePacket: %v", err)
				}
			}
		}
		if out, _ := srv.Poll(now); len(out) > 0 {
			for _, d := range out {
				cp := append([]byte(nil), d...)
				if _, err := cli.HandlePacket(now, cp); err != nil {
					t.Fatalf("cli HandlePacket: %v", err)
				}
			}
		}
	}
	if cli.State() != StateConnected || srv.State() != StateConnected {
		t.Fatalf("handshake bricked after spoofed epoch-0 high-seq record: cli=%v srv=%v (srv replays=%d)",
			cli.State(), srv.State(), srv.Stats().Replays)
	}
}

// TestSecEpoch0HandshakeAfterRead1AndPostHandshake verifies that:
//  1. An unauthenticated epoch-0 handshake record while waiting for epoch-1
//     Finished cannot abort the handshake.
//  2. Once connected and epoch-1 ApplicationData has been received by the
//     server, spoofed epoch-0 handshake records cannot force infinite flight
//     retransmissions.
func TestSecEpoch0HandshakeAfterRead1AndPostHandshake(t *testing.T) {
	testCerts(t)
	now := time.Unix(1000, 0)
	cli := New(Config{Role: Client, Certificate: ecCert, SRTPProfiles: allSRTP, VerifyPeer: fpCheck(ecCert2)})
	srv := New(Config{Role: Server, Certificate: ecCert2, SRTPProfiles: allSRTP, VerifyPeer: fpCheck(ecCert)})

	cli.Start(now)
	var heldServerFlight [][]byte
	for step := 0; step < 20; step++ {
		now = now.Add(5 * time.Millisecond)
		if out, _ := cli.Poll(now); len(out) > 0 {
			for _, d := range out {
				if _, err := srv.HandlePacket(now, append([]byte(nil), d...)); err != nil {
					t.Fatalf("srv: %v", err)
				}
			}
		}
		if out, _ := srv.Poll(now); len(out) > 0 {
			if cli.step == stepCWaitFinished && srv.hsDone {
				heldServerFlight = out
				break
			}
			for _, d := range out {
				if _, err := cli.HandlePacket(now, append([]byte(nil), d...)); err != nil {
					t.Fatalf("cli: %v", err)
				}
			}
		}
	}
	if cli.read1 == nil || cli.step != stepCWaitFinished {
		t.Fatalf("expected client in stepCWaitFinished with read1 set; got step=%v read1=%v", cli.step, cli.read1 != nil)
	}

	// Build a spoofed epoch-0 handshake record claiming an oversized length
	// at cli.recvSeq; it must be dropped, not fail the connection.
	hs := make([]byte, handshakeHeaderLen)
	hs[0] = typeFinished
	secPut24(hs[1:], 1<<20)
	binary.BigEndian.PutUint16(hs[4:], cli.recvSeq)
	secPut24(hs[6:], 0)
	secPut24(hs[9:], 0)
	rec := make([]byte, recordHeaderLen+len(hs))
	rec[0] = ctHandshake
	binary.BigEndian.PutUint16(rec[1:], versionDTLS12)
	binary.BigEndian.PutUint16(rec[3:], 0)
	secPut48(rec[5:], 999)
	binary.BigEndian.PutUint16(rec[11:], uint16(len(hs)))
	copy(rec[recordHeaderLen:], hs)

	if _, err := cli.HandlePacket(now, rec); err != nil {
		t.Fatalf("unauthenticated epoch-0 handshake record killed client in stepCWaitFinished: %v", err)
	}
	if cli.State() == StateFailed {
		t.Fatalf("client failed on spoofed epoch-0 handshake record in stepCWaitFinished")
	}

	// Complete the handshake and send authenticated epoch-1 app data to server.
	for _, d := range heldServerFlight {
		if _, err := cli.HandlePacket(now, append([]byte(nil), d...)); err != nil {
			t.Fatalf("cli finish: %v", err)
		}
	}
	if cli.State() != StateConnected || srv.State() != StateConnected {
		t.Fatalf("expected connected: cli=%v srv=%v", cli.State(), srv.State())
	}
	app, err := cli.Seal([]byte("hello"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if got, err := srv.HandlePacket(now, app); err != nil || len(got) != 1 {
		t.Fatalf("srv app data: got=%d err=%v", len(got), err)
	}

	// After receiving authenticated app data, a spoofed epoch-0 handshake
	// record with seq=0 must NOT cause server flight retransmissions.
	now = now.Add(time.Second)
	hsOld := make([]byte, handshakeHeaderLen)
	hsOld[0] = typeClientHello
	binary.BigEndian.PutUint16(hsOld[4:], 0)
	recOld := make([]byte, recordHeaderLen+len(hsOld))
	recOld[0] = ctHandshake
	binary.BigEndian.PutUint16(recOld[1:], versionDTLS12)
	binary.BigEndian.PutUint16(recOld[3:], 0)
	secPut48(recOld[5:], 1000)
	binary.BigEndian.PutUint16(recOld[11:], uint16(len(hsOld)))
	copy(recOld[recordHeaderLen:], hsOld)

	retxBefore := srv.Stats().Retransmits
	if _, err := srv.HandlePacket(now, recOld); err != nil {
		t.Fatalf("srv HandlePacket old epoch-0: %v", err)
	}
	out, _ := srv.Poll(now)
	if srv.Stats().Retransmits > retxBefore || len(out) > 0 {
		t.Fatalf("server retransmitted flight (%d datagrams) on spoofed epoch-0 packet after app data", len(out))
	}
}

// TestSecMediaOnlyServerClearsFlightAfterTimeout verifies that a DTLS server
// on a media-only call (no epoch-1 application data ever received) clears its
// retained final flight after HandshakeTimeout so spoofed epoch-0 handshake
// records cannot force retransmissions indefinitely.
func TestSecMediaOnlyServerClearsFlightAfterTimeout(t *testing.T) {
	testCerts(t)
	now := time.Unix(1000, 0)
	cli := New(Config{Role: Client, Certificate: ecCert, SRTPProfiles: allSRTP, VerifyPeer: fpCheck(ecCert2)})
	srv := New(Config{Role: Server, Certificate: ecCert2, SRTPProfiles: allSRTP, VerifyPeer: fpCheck(ecCert)})

	cli.Start(now)
	for step := 0; step < 32 && (cli.State() != StateConnected || srv.State() != StateConnected); step++ {
		now = now.Add(5 * time.Millisecond)
		if out, _ := cli.Poll(now); len(out) > 0 {
			for _, d := range out {
				if _, err := srv.HandlePacket(now, append([]byte(nil), d...)); err != nil {
					t.Fatalf("srv: %v", err)
				}
			}
		}
		if out, _ := srv.Poll(now); len(out) > 0 {
			for _, d := range out {
				if _, err := cli.HandlePacket(now, append([]byte(nil), d...)); err != nil {
					t.Fatalf("cli: %v", err)
				}
			}
		}
	}
	if cli.State() != StateConnected || srv.State() != StateConnected {
		t.Fatalf("handshake did not complete: cli=%v srv=%v", cli.State(), srv.State())
	}
	// Advance past HandshakeTimeout without sending any epoch-1 application data.
	now = now.Add(srv.lim.HandshakeTimeout + time.Second)
	hsOld := make([]byte, handshakeHeaderLen)
	hsOld[0] = typeClientHello
	binary.BigEndian.PutUint16(hsOld[4:], 0)
	recOld := make([]byte, recordHeaderLen+len(hsOld))
	recOld[0] = ctHandshake
	binary.BigEndian.PutUint16(recOld[1:], versionDTLS12)
	binary.BigEndian.PutUint16(recOld[3:], 0)
	secPut48(recOld[5:], 1000)
	binary.BigEndian.PutUint16(recOld[11:], uint16(len(hsOld)))
	copy(recOld[recordHeaderLen:], hsOld)

	retxBefore := srv.Stats().Retransmits
	if _, err := srv.HandlePacket(now, recOld); err != nil {
		t.Fatalf("srv HandlePacket: %v", err)
	}
	out, _ := srv.Poll(now)
	if srv.Stats().Retransmits > retxBefore || len(out) > 0 || len(srv.flight) > 0 {
		t.Fatalf("media-only server retained/retransmitted flight after HandshakeTimeout (retx=%d out=%d flight=%d)",
			srv.Stats().Retransmits-retxBefore, len(out), len(srv.flight))
	}
}
