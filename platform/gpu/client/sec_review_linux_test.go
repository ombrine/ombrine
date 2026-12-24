//go:build linux && !android && !nogpu

package client

import (
	"bytes"
	"encoding/binary"
	"syscall"
	"testing"
	"time"

	"browser/platform/gpu/proto"
)

// TestCrossSiteAsyncHangDoesNotBanInnocentSite verifies that when Site A
// flushes async commands to a shared helper and stalls it, an innocent Site B
// that subsequently blocks in Sync() and hits the deadline is NOT falsely
// banned as guilty for the session.
func TestCrossSiteAsyncHangDoesNotBanInnocentSite(t *testing.T) {
	h, peer := newTestHelper(t)
	siteA, err := h.newConn(OpenOptions{Version: 2, Site: "attacker.example"})
	if err != nil {
		t.Fatal(err)
	}
	siteB, err := h.newConn(OpenOptions{Version: 2, Site: "innocent.example"})
	if err != nil {
		t.Fatal(err)
	}
	// Mark contexts created so commands go out with OpContext.
	h.mu.Lock()
	siteA.created = true
	siteB.created = true
	h.mu.Unlock()

	// Drain peer socket without replying so the helper appears hung after
	// receiving both Site A's flushed command and Site B's Sync.
	go func() {
		buf := make([]byte, proto.MaxMessage)
		for {
			if _, err := syscall.Read(peer, buf); err != nil {
				return
			}
		}
	}()

	// Site A flushes async work (no Sync).
	siteA.Enc().Op(proto.OpFinish)
	if err := siteA.Flush(); err != nil {
		t.Fatal(err)
	}
	// Innocent Site B calls Sync() and hits the timeout.
	_, err = siteB.Sync(120 * time.Millisecond)
	if err == nil {
		t.Fatal("expected Sync timeout error")
	}
	h.awaitDeath()
	if ok, why := h.sup.pol.allowed("innocent.example"); !ok {
		t.Fatalf("innocent.example was falsely banned as guilty: %s", why)
	}
}

// TestForgedReplyFloodKillsHelper verifies that a compromised GPU helper
// flooding unsolicited replies with unknown tokens is killed instead of
// spinning reader() CPU indefinitely.
func TestForgedReplyFloodKillsHelper(t *testing.T) {
	h, peer := newTestHelper(t)
	c, err := h.newConn(OpenOptions{Version: 2})
	if err != nil {
		t.Fatal(err)
	}
	lost := make(chan struct{})
	c.SetOnLost(func() { close(lost) })

	// Send 64 unsolicited replies with bogus tokens.
	for i := uint32(1); i <= 64; i++ {
		_, _ = syscall.Write(peer, proto.AppendReply(nil, &proto.Reply{Token: 10000 + i}))
	}
	select {
	case <-lost:
	case <-time.After(1 * time.Second):
		t.Fatalf("helper survived 64 forged-token replies (dropped=%d)", h.stats().dropped)
	}
}

// TestDownloadAreaZeroedBetweenSites verifies that shared download memory
// released by one site is zeroed before being allocated to another site.
func TestDownloadAreaZeroedBetweenSites(t *testing.T) {
	h, peer := newTestHelper(t)
	// Echo OpReply tokens cleanly.
	go func() {
		buf := make([]byte, proto.MaxMessage)
		for {
			n, err := syscall.Read(peer, buf)
			if err != nil {
				return
			}
			if n >= 8 {
				op := proto.Op(binary.LittleEndian.Uint32(buf[n-8:]) >> 16)
				if op == proto.OpReply {
					tok := binary.LittleEndian.Uint32(buf[n-4:])
					_, _ = syscall.Write(peer, proto.AppendReply(nil, &proto.Reply{Token: tok}))
				}
			}
		}
	}()

	siteA, err := h.newConn(OpenOptions{Version: 2, Site: "a.example"})
	if err != nil {
		t.Fatal(err)
	}
	refA, err := siteA.Download(256)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate helper writing sensitive pixel data from Site A into download area.
	for i := uint32(0); i < refA.Len; i++ {
		h.shm[refA.Off+i] = 0xDE
	}
	siteA.Close()

	siteB, err := h.newConn(OpenOptions{Version: 2, Site: "b.example"})
	if err != nil {
		t.Fatal(err)
	}
	refB, err := siteB.Download(256)
	if err != nil {
		t.Fatal(err)
	}
	// Trigger Sync so Site B can read refB (and inspect underlying shm).
	if _, err := siteB.Sync(time.Second); err != nil {
		t.Fatal(err)
	}
	got := siteB.Downloaded(refB)
	if !bytes.Equal(got, make([]byte, 256)) {
		t.Fatalf("download slot handed to siteB still contained stale bytes from siteA (first byte %#x)", got[0])
	}
	siteB.Close()
}
