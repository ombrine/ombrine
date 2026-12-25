package turn

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"testing"
	"time"

	"browser/rtc"
	"browser/rtc/stun"
)

// TestSecAuthDowngradeAndUnauthedError verifies that:
//  1. A client with credentials rejects an unauthenticated 200 Allocate Success.
//  2. Once authenticated, a client ignores unauthenticated fatal error responses
//     (such as 403/500 without MESSAGE-INTEGRITY).
func TestSecAuthDowngradeAndUnauthedError(t *testing.T) {
	// Case 1: unauthenticated 200 Allocate Success when credentials are set.
	c := NewClient(Config{Server: srvAddr, Username: "u", Credential: "p"})
	c.Allocate(t0)
	out, _ := c.Poll(t0)
	if len(out) != 1 {
		t.Fatalf("expected initial Allocate, got %d", len(out))
	}
	req, err := stun.Parse(out[0])
	if err != nil {
		t.Fatal(err)
	}
	spoofOK := &stun.Message{
		Type:          stun.NewType(stun.MethodAllocate, stun.ClassSuccess),
		TransactionID: req.TransactionID,
	}
	spoofOK.AddXORAddr(stun.AttrXORRelayedAddress, relayAP)
	spoofOK.AddXORAddr(stun.AttrXORMappedAddress, mappedAP)
	spoofOK.AddUint32(stun.AttrLifetime, 600)
	c.HandlePacket(t0, spoofOK.Marshal(nil, nil, true), srvAddr)
	if c.State() == StateAllocated {
		t.Fatalf("TURN client accepted unauthenticated 200 Allocate Success despite configured credentials")
	}

	// Case 2: unauthenticated 500 error after authentication must be ignored.
	fs := newFake(t)
	c2 := NewClient(Config{Server: srvAddr, Username: "u", Credential: "p"})
	c2.Allocate(t0)
	now := t0
	for i := 0; i < 4 && c2.State() != StateAllocated; i++ {
		out, _ := c2.Poll(now)
		for _, pkt := range out {
			if resp := fs.serve(pkt); resp != nil {
				c2.HandlePacket(now, resp, srvAddr)
			}
		}
		now = now.Add(10 * time.Millisecond)
	}
	if c2.State() != StateAllocated {
		t.Fatalf("failed to allocate: %v", c2.State())
	}
	now = now.Add(550 * time.Second)
	out, _ = c2.Poll(now)
	if len(out) == 0 {
		t.Fatalf("expected Refresh request")
	}
	refReq, err := stun.Parse(out[0])
	if err != nil {
		t.Fatal(err)
	}
	spoofErr := &stun.Message{
		Type:          stun.NewType(stun.MethodRefresh, stun.ClassError),
		TransactionID: refReq.TransactionID,
	}
	spoofErr.AddErrorCode(500, "spoofed")
	c2.HandlePacket(now, spoofErr.Marshal(nil, nil, true), srvAddr)
	if c2.State() != StateAllocated {
		t.Fatalf("unauthenticated 500 error tore down authenticated TURN allocation: state=%v", c2.State())
	}
}

// TestSecMaxTransactionsNoWedgeAndUnconfirmedData verifies that exceeding
// maxTransactions does not leave permissions wedged forever and that Data
// indications for unconfirmed permissions are dropped.
func TestSecMaxTransactionsNoWedgeAndUnconfirmedData(t *testing.T) {
	fs := newFake(t)
	c := NewClient(Config{Server: srvAddr, Username: "u", Credential: "p"})
	c.Allocate(t0)
	now := t0
	for i := 0; i < 4 && c.State() != StateAllocated; i++ {
		out, _ := c.Poll(now)
		for _, pkt := range out {
			if resp := fs.serve(pkt); resp != nil {
				c.HandlePacket(now, resp, srvAddr)
			}
		}
		now = now.Add(10 * time.Millisecond)
	}
	if c.State() != StateAllocated {
		t.Fatalf("allocate failed: %v", c.State())
	}

	for i := 0; i < maxTransactions+10; i++ {
		ip := netip.AddrFrom4([4]byte{192, 0, 2, byte(i + 1)})
		c.Permit(now, ip)
	}
	unconfPeer := netip.AddrPortFrom(netip.AddrFrom4([4]byte{192, 0, 2, 1}), 5000)
	ind := &stun.Message{Type: stun.NewType(stun.MethodData, stun.ClassIndication)}
	ind.AddXORAddr(stun.AttrXORPeerAddress, unconfPeer)
	ind.Add(stun.AttrData, []byte("unconfirmed"))
	if _, _, ok := c.HandlePacket(now, ind.Marshal(nil, nil, false), srvAddr); ok {
		t.Fatalf("HandlePacket accepted Data indication for unconfirmed permission")
	}

	out, _ := c.Poll(now)
	for _, pkt := range out {
		if resp := fs.serve(pkt); resp != nil {
			c.HandlePacket(now, resp, srvAddr)
		}
	}
	overflowIP := netip.AddrFrom4([4]byte{192, 0, 2, byte(maxTransactions + 1)})
	c.Permit(now, overflowIP)
	out, _ = c.Poll(now)
	if len(out) == 0 {
		t.Fatalf("overflow peer %v was permanently wedged in c.perms with no transaction", overflowIP)
	}
}

// TestSecOversizedSendToAndRelayedAddrValidation verifies SendTo rejects
// payloads that would overflow 16-bit STUN/ChannelData framing, and that
// onSuccess unmaps/validates XOR-RELAYED-ADDRESS.
func TestSecOversizedSendToAndRelayedAddrValidation(t *testing.T) {
	fs := newFake(t)
	c := NewClient(Config{Server: srvAddr, Username: "u", Credential: "p"})
	c.Allocate(t0)
	now := t0
	for i := 0; i < 4 && c.State() != StateAllocated; i++ {
		out, _ := c.Poll(now)
		for _, pkt := range out {
			if resp := fs.serve(pkt); resp != nil {
				c.HandlePacket(now, resp, srvAddr)
			}
		}
		now = now.Add(10 * time.Millisecond)
	}
	c.Permit(now, peerAP.Addr())
	for _, pkt := range func() [][]byte { o, _ := c.Poll(now); return o }() {
		if resp := fs.serve(pkt); resp != nil {
			c.HandlePacket(now, resp, srvAddr)
		}
	}
	big := make([]byte, 65530)
	wire, err := c.SendTo(now, big, peerAP)
	if !errors.Is(err, rtc.ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge for 65530-byte SendTo payload, got err=%v wireLen=%d", err, len(wire))
	}

	// Hostile server returning a multicast XOR-RELAYED-ADDRESS must not succeed.
	c2 := NewClient(Config{Server: srvAddr, Username: "u", Credential: "p"})
	c2.Allocate(t0)
	out, _ := c2.Poll(t0)
	c2.HandlePacket(t0, fs.serve(out[0]), srvAddr) // 401
	out, _ = c2.Poll(t0)
	req2, _ := stun.Parse(out[0])
	badOK := &stun.Message{
		Type:          stun.NewType(stun.MethodAllocate, stun.ClassSuccess),
		TransactionID: req2.TransactionID,
	}
	badOK.AddXORAddr(stun.AttrXORRelayedAddress, netip.MustParseAddrPort("224.0.0.1:5000"))
	badOK.AddXORAddr(stun.AttrXORMappedAddress, mappedAP)
	badOK.AddUint32(stun.AttrLifetime, 600)
	c2.HandlePacket(t0, badOK.Marshal(nil, fs.key(), true), srvAddr)
	if c2.State() == StateAllocated {
		t.Fatalf("TURN client accepted multicast XOR-RELAYED-ADDRESS 224.0.0.1:5000")
	}

	// Hostile 401 with huge PASSWORD-ALGORITHMS must not cause wrapped STUN framing.
	c3 := NewClient(Config{Server: srvAddr, Username: "u", Credential: "p"})
	c3.Allocate(t0)
	out, _ = c3.Poll(t0)
	req3, _ := stun.Parse(out[0])
	huge401 := &stun.Message{
		Type:          stun.NewType(stun.MethodAllocate, stun.ClassError),
		TransactionID: req3.TransactionID,
	}
	huge401.AddErrorCode(401, "auth")
	huge401.AddString(stun.AttrRealm, "example.org")
	huge401.AddString(stun.AttrNonce, "n1")
	pwAlgs := make([]byte, 65000)
	for i := 0; i < 16; i++ {
		binary.BigEndian.PutUint16(pwAlgs[i*4:], stun.PasswordAlgMD5)
	}
	huge401.Add(stun.AttrPasswordAlgorithms, pwAlgs)
	c3.HandlePacket(t0, huge401.Marshal(nil, nil, true), srvAddr)
	out, _ = c3.Poll(t0)
	for _, pkt := range out {
		if len(pkt) >= stun.HeaderSize {
			hdrLen := int(binary.BigEndian.Uint16(pkt[2:4]))
			if stun.HeaderSize+hdrLen != len(pkt) {
				t.Fatalf("huge PASSWORD-ALGORITHMS caused wrapped STUN length: hdr=%d actual=%d",
					stun.HeaderSize+hdrLen, len(pkt))
			}
		}
	}
}

// TestSecResendAndPollDoNotWedgePending verifies that:
//  1. resend() invokes onFailure when c.request rejects a retry due to a full
//     transaction table (e.g., txRefresh raised len(txs) to maxTransactions+1),
//     rather than leaving a permission wedged with pending=true.
//  2. Poll() only marks permissions/channels pending=true when c.request
//     succeeds, so a full transaction table cannot permanently wedge refreshes
//     or prevent unused channel cleanup.
func TestSecResendAndPollDoNotWedgePending(t *testing.T) {
	fs := newFake(t)
	c := NewClient(Config{Server: srvAddr, Username: "u", Credential: "p"})
	c.Allocate(t0)
	now := t0
	for i := 0; i < 4 && c.State() != StateAllocated; i++ {
		out, _ := c.Poll(now)
		for _, pkt := range out {
			if resp := fs.serve(pkt); resp != nil {
				c.HandlePacket(now, resp, srvAddr)
			}
		}
		now = now.Add(10 * time.Millisecond)
	}
	if c.State() != StateAllocated {
		t.Fatalf("allocate failed: %v", c.State())
	}

	// Case 1: fill c.txs to maxTransactions with permissions, then add a
	// txRefresh (len(c.txs) == maxTransactions+1). Send a 438 Stale Nonce for
	// one of the permissions so resend() deletes it (leaving len == maxTransactions)
	// and c.request fails; the unconfirmed permission must be removed, not wedged.
	var firstPermIP netip.Addr
	for i := 0; i < maxTransactions; i++ {
		ip := netip.AddrFrom4([4]byte{192, 0, 2, byte(i + 1)})
		if i == 0 {
			firstPermIP = ip
		}
		if err := c.Permit(now, ip); err != nil {
			t.Fatalf("Permit %d: %v", i, err)
		}
	}
	if !c.request(now, &transaction{kind: txRefresh, lifetime: 600}) {
		t.Fatal("expected txRefresh to use bypass slot")
	}
	var targetTx *transaction
	for _, tx := range c.txs {
		if tx.kind == txPermission && tx.peer.Addr() == firstPermIP {
			targetTx = tx
			break
		}
	}
	if targetTx == nil {
		t.Fatal("missing permission tx")
	}
	stale438 := &stun.Message{
		Type:          stun.NewType(stun.MethodCreatePermission, stun.ClassError),
		TransactionID: targetTx.id,
	}
	stale438.AddErrorCode(438, "stale nonce")
	stale438.AddString(stun.AttrRealm, fs.realm)
	stale438.AddString(stun.AttrNonce, "new-nonce")
	c.HandlePacket(now, stale438.Marshal(nil, nil, true), srvAddr)
	if p := c.perms[firstPermIP]; p != nil && p.pending {
		t.Fatalf("resend() left permission %v permanently wedged with pending=true", firstPermIP)
	}

	// Case 2: confirmed permission and channel due for refresh while c.txs is
	// full must NOT be marked pending=true, must schedule a future retry, and
	// unused channels must still lapse on the next Poll.
	c2 := NewClient(Config{Server: srvAddr, Username: "u", Credential: "p"})
	c2.Allocate(t0)
	now2 := t0
	for i := 0; i < 4 && c2.State() != StateAllocated; i++ {
		out, _ := c2.Poll(now2)
		for _, pkt := range out {
			if resp := fs.serve(pkt); resp != nil {
				c2.HandlePacket(now2, resp, srvAddr)
			}
		}
		now2 = now2.Add(10 * time.Millisecond)
	}
	if _, err := c2.SendTo(now2, []byte("hi"), peerAP); err != nil {
		t.Fatalf("SendTo: %v", err)
	}
	for _, pkt := range func() [][]byte { o, _ := c2.Poll(now2); return o }() {
		if resp := fs.serve(pkt); resp != nil {
			c2.HandlePacket(now2, resp, srvAddr)
		}
	}
	p := c2.perms[peerAP.Addr()]
	ch := c2.chans[peerAP]
	if p == nil || !p.confirmed || ch == nil || !ch.confirmed {
		t.Fatalf("expected confirmed perm & channel: perm=%+v ch=%+v", p, ch)
	}
	// Mark both used and due for refresh, while stuffing c2.txs to maxTransactions.
	p.used = true
	ch.used = true
	refreshDue := ch.refreshAt
	if p.refreshAt.After(refreshDue) {
		refreshDue = p.refreshAt
	}
	// Keep allocation and permission from expiring at refreshDue.
	c2.expires = refreshDue.Add(10 * time.Minute)
	c2.refreshAt = refreshDue.Add(5 * time.Minute)
	p.expires = refreshDue.Add(5 * time.Minute)
	for len(c2.txs) < maxTransactions {
		id := stun.NewTransactionID()
		c2.txs[id] = &transaction{id: id, kind: txPermission, deadline: refreshDue.Add(time.Minute)}
	}
	_, next := c2.Poll(refreshDue)
	if p.pending {
		t.Fatalf("Poll() wedged permission pending=true when transaction table was full")
	}
	if ch.pending {
		t.Fatalf("Poll() wedged channel pending=true when transaction table was full")
	}
	if !next.After(refreshDue) {
		t.Fatalf("Poll() returned non-future next=%v at now=%v (would busy-spin)", next, refreshDue)
	}
	// Once marked unused and retry arrives, the channel must be cleaned up.
	ch.used = false
	c2.Poll(next)
	if c2.chans[peerAP] != nil {
		t.Fatalf("unused channel was not cleaned up after failed Poll refresh")
	}
}
