package ice

import (
	"net/netip"
	"strings"
	"time"

	"browser/rtc"
	"browser/rtc/stun"
	"browser/rtc/turn"
)

// ---- inbound ----

// drain processes everything the readers queued and the pollable sockets.
func (a *Agent) drain(now time.Time) {
	for round := 0; round < 4; round++ {
		a.items = a.in.take(a.items[:0])
		for i := range a.items {
			a.handleItem(now, &a.items[i])
			a.items[i] = inItem{}
		}
		polled := 0
		for _, s := range a.socks {
			if s.poll == nil || s.closed {
				continue
			}
			for k := 0; k < 256; k++ {
				b := rtc.GetBuffer()
				n, from, ok := s.poll.TryReadFrom(b.Space())
				if !ok {
					b.Release()
					break
				}
				polled++
				if n >= rtc.BufferSize || n <= 0 {
					b.Release()
					continue
				}
				b.SetLen(n)
				a.handleDatagram(now, s, b, from)
			}
		}
		if len(a.items) == 0 && polled == 0 {
			return
		}
	}
}

func (a *Agent) handleItem(now time.Time, it *inItem) {
	switch it.kind {
	case itemDatagram:
		s := a.socks[it.id]
		if s == nil || s.closed {
			it.buf.Release()
			return
		}
		a.handleDatagram(now, s, it.buf, it.from)
	case itemSockClosed:
		if s := a.socks[it.id]; s != nil {
			a.closeSock(s)
		}
	case itemStream:
		a.handleStream(now, it.id, it.data)
	case itemStreamClosed:
		a.streamClosed(it.id)
	case itemDialed:
		a.dialed(now, it)
	case itemResolved:
		delete(a.resolving, it.name)
		if it.err == nil {
			addrs := make([]netip.Addr, 0, len(it.addrs))
			for _, ad := range it.addrs {
				addrs = append(addrs, ad.Unmap())
			}
			a.resolved[it.name] = addrs
		} else {
			a.resolved[it.name] = []netip.Addr{}
			a.warn("ice: resolving a server name failed")
		}
		a.startSTUN(now)
		a.startTURN(now)
		a.checkGatherDone()
	case itemMDNS:
		a.mdnsActive--
		key := "mdns:" + it.name
		if len(a.resolved) < 4*a.lim.MaxRemoteCandidates {
			a.resolved[key] = it.addrs
		}
		waiting := a.mdnsWait[it.name]
		delete(a.mdnsWait, it.name)
		for _, w := range waiting {
			if w.gen == a.cur.n && a.cur.mdnsPending > 0 {
				a.cur.mdnsPending--
			}
		}
		if len(it.addrs) > 0 {
			for _, w := range waiting {
				if w.gen != a.cur.n {
					continue // stale generation after ICE restart
				}
				c := w.cand
				c.Addr = netip.AddrPortFrom(it.addrs[0].Unmap(), c.Addr.Port())
				if c.Ufrag == "" || c.Ufrag == a.cur.remote.ufrag {
					if err := a.addRemote(a.cur, c); err != nil {
						a.warn("ice: mDNS candidate dropped: %v", err)
					}
				}
			}
		}
		a.startMDNS()
	}
}

func (a *Agent) handleDatagram(now time.Time, s *udpSock, b *rtc.Buffer, from netip.AddrPort) {
	from = netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
	data := b.Bytes()
	// A STUN server may share the TURN server's address: answers to our
	// srflx queries go to the query, not to the TURN client.
	if stun.Is(data) {
		var id [12]byte
		copy(id[:], data[8:20])
		if ref, ok := a.txs[id]; ok && ref.query != nil {
			a.handleBase(now, s.host, b, data, from, nil)
			return
		}
	}
	// TURN/UDP server traffic on this socket.
	for _, r := range a.relays {
		if r.sock == s && from == r.server {
			payload, peer, ok := r.client.HandlePacket(now, data, from)
			a.relayStateChanged(now, r)
			if ok && r.cand != nil {
				a.handleBase(now, r.cand, nil, payload, peer, nil)
			}
			b.Release()
			return
		}
	}
	if s.host == nil {
		b.Release()
		return
	}
	a.handleBase(now, s.host, b, data, from, nil)
}

func (a *Agent) handleStream(now time.Time, id int, msg []byte) {
	if r := a.streamRly[id]; r != nil {
		payload, peer, ok := r.client.HandlePacket(now, msg, r.server)
		a.relayStateChanged(now, r)
		if ok && r.cand != nil {
			a.handleBase(now, r.cand, nil, payload, peer, nil)
		}
		return
	}
	if p := a.streamPair[id]; p != nil && p.tcp != nil {
		a.handleBase(now, p.local, nil, msg, p.remote.addr, p)
	}
}

func (a *Agent) streamClosed(id int) {
	st := a.streams[id]
	if st == nil {
		return
	}
	st.closed = true
	delete(a.streams, id)
	a.releaseSocket()
	if r := a.streamRly[id]; r != nil {
		delete(a.streamRly, id)
		r.stream = nil
		if r.client.State() != turn.StateClosed {
			a.warn("ice: TURN connection to the %s server closed", r.url.scheme)
		}
		a.failRelay(r, "connection closed")
		if r.cand == nil {
			r.done = true
		}
		a.checkGatherDone()
	}
	if p := a.streamPair[id]; p != nil {
		delete(a.streamPair, id)
		p.tcp = nil
		a.failPair(p)
	}
}

func (a *Agent) dialed(now time.Time, it *inItem) {
	v := a.dials[it.id]
	delete(a.dials, it.id)
	if v == nil {
		if it.conn != nil {
			it.conn.Close()
		}
		return
	}
	switch x := v.(type) {
	case *relay:
		if it.err != nil || it.conn == nil {
			a.releaseSocket()
			a.warn("ice: connecting to the TURN server over %s failed", x.url.relayProto())
			x.done = true
			a.checkGatherDone()
			return
		}
		st := &streamConn{id: a.id(), kind: streamTURN, conn: it.conn, remote: x.server}
		a.streams[st.id] = st
		a.streamRly[st.id] = x
		x.stream = st
		a.startStream(st)
		x.client.Allocate(now)
	case *pair:
		a.tcpDials--
		x.tcpDialing = false
		if it.err != nil || it.conn == nil || x.state == pairFailed {
			if it.conn != nil {
				it.conn.Close()
			}
			a.releaseSocket()
			a.failPair(x)
			return
		}
		st := &streamConn{id: a.id(), kind: streamICETCP, conn: it.conn, remote: x.remote.addr}
		a.streams[st.id] = st
		a.streamPair[st.id] = x
		x.tcp = st
		a.startStream(st)
		a.sendCheck(now, x, x.tx != nil && x.tx.useCand)
	}
}

// handleBase processes a packet that arrived on a local base from a
// remote address (tcp is the ICE-TCP pair it came on). b, when non-nil,
// holds data and is consumed.
func (a *Agent) handleBase(now time.Time, base *localCand, b *rtc.Buffer, data []byte, from netip.AddrPort, tcp *pair) {
	from = netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
	if stun.Is(data) {
		a.handleSTUN(now, base, data, from, tcp)
		b.Release()
		return
	}
	// Application data: only from a validated remote.
	p := tcp
	if p == nil {
		p = a.dataPair(base, from)
	}
	if p == nil || p.state == pairFailed || !(p.state == pairSucceeded || p.remoteValidated) || a.cfg.Policy.RelayOnly && base.relay == nil {
		a.dropped++
		b.Release()
		return
	}
	p.lastRecv = now
	p.st.BytesReceived += uint64(len(data))
	p.st.PacketsReceived++
	p.st.LastPacketRcv = now
	if len(a.recvQ) >= maxRecvQueue {
		a.dropped++
		b.Release()
		return
	}
	if b == nil {
		b = rtc.GetBuffer()
		if len(data) > rtc.BufferSize {
			a.dropped++
			b.Release()
			return
		}
		copy(b.Space(), data)
		b.SetLen(len(data))
	}
	a.recvQ = append(a.recvQ, b)
}

// dataPair finds the validated pair a datagram from (base, from) belongs
// to: the newest pair with that 5-tuple, else the selected pair or a pair
// of the previous generation (an ICE restart creates a second pair for the
// same addresses).
func (a *Agent) dataPair(base *localCand, from netip.AddrPort) *pair {
	ok := func(p *pair) bool {
		return p != nil && p.state != pairFailed && (p.state == pairSucceeded || p.remoteValidated)
	}
	if p := a.byKey[pairKey{base, from}]; ok(p) {
		return p
	}
	if s := a.selected; s != nil && s.local == base && s.remote.addr == from && ok(s) {
		return s
	}
	for _, g := range []*generation{a.cur, a.old} {
		if g == nil {
			continue
		}
		if p := findPair(g, base, from); ok(p) {
			return p
		}
	}
	return nil
}

func (a *Agent) handleSTUN(now time.Time, base *localCand, raw []byte, from netip.AddrPort, tcp *pair) {
	m, err := stun.Parse(raw)
	if err != nil {
		a.dropped++
		return
	}
	switch m.Type.Class() {
	case stun.ClassRequest:
		if m.Type.Method() == stun.MethodBinding {
			a.handleRequest(now, base, m, raw, from, tcp)
		}
	case stun.ClassSuccess, stun.ClassError:
		ref, ok := a.txs[m.TransactionID]
		if !ok {
			return
		}
		if ref.query != nil {
			a.handleQueryResponse(now, ref.query, m, from)
			return
		}
		a.handleCheckResponse(now, ref.pair, base, m, raw, from)
	case stun.ClassIndication:
		// Binding indications are keepalives: refresh the receive time.
		if p := a.dataPair(base, from); p != nil {
			p.lastRecv = now
		}
	}
}

func (a *Agent) handleQueryResponse(now time.Time, q *stunQuery, m *stun.Message, from netip.AddrPort) {
	if from != q.server || q.done {
		return
	}
	q.done = true
	delete(a.txs, q.id)
	if m.Type.Class() != stun.ClassSuccess {
		a.checkGatherDone()
		return
	}
	if mapped, ok := m.MappedAddress(); ok {
		mapped = netip.AddrPortFrom(mapped.Addr().Unmap(), mapped.Port())
		if mapped.Addr().Is4() == q.sock.base.Addr().Is4() && !mapped.Addr().IsUnspecified() && mapped.Port() != 0 {
			a.addSrflx(q.sock, mapped, q.url)
		}
	}
	a.checkGatherDone()
}

// generationFor finds the generation a request's USERNAME addresses.
func (a *Agent) generationFor(user string) *generation {
	lu, ru, ok := strings.Cut(user, ":")
	if !ok {
		return nil
	}
	for _, g := range []*generation{a.cur, a.old} {
		if g == nil || g.local.ufrag != lu {
			continue
		}
		if g.remote.ufrag == "" || g.remote.ufrag == ru {
			return g
		}
	}
	// Same local ufrag in both generations: prefer the current one.
	if a.cur.local.ufrag == lu && a.cur.remote.ufrag == "" {
		return a.cur
	}
	return nil
}

func (a *Agent) handleRequest(now time.Time, base *localCand, m *stun.Message, raw []byte, from netip.AddrPort, tcp *pair) {
	user, ok := m.String(stun.AttrUsername, stun.MaxUsername)
	if !ok || !m.HasIntegrity || !m.HasFingerprint {
		a.dropped++
		return
	}
	g := a.generationFor(user)
	if g == nil || !m.CheckIntegrity(raw, []byte(g.local.pwd)) {
		a.dropped++
		return
	}
	if a.cfg.Policy.RelayOnly && base.relay == nil {
		a.dropped++
		return
	}
	if why := remoteRefused(&a.cfg.Policy, from, base.protocol()); why != "" && tcp == nil {
		a.dropped++
		return
	}
	// Never answer a check on a pair we would refuse to form (a loopback
	// relay reaching a LAN host base): the peer would take the success as
	// a valid pair and nominate it, while learnFromRequest drops the
	// nomination, so each side selects a different pair and nothing on
	// top of ICE (DTLS) ever connects. Silence lets the peer fail it.
	if tcp == nil && !base.tcpActive && !compatible(base, &remoteCand{c: Candidate{Protocol: "udp"}, addr: from}) {
		a.dropped++
		return
	}
	// Role conflict (RFC 8445 7.3.1.1).
	if tb, ok := m.Uint64(stun.AttrICEControlling); ok && a.controlling {
		if a.tieBreaker >= tb {
			a.respondError(now, base, m, from, tcp, g, stun.CodeRoleConflict)
			return
		}
		a.switchRole(false)
	} else if tb, ok := m.Uint64(stun.AttrICEControlled); ok && !a.controlling {
		if a.tieBreaker >= tb {
			a.switchRole(true)
		} else {
			a.respondError(now, base, m, from, tcp, g, stun.CodeRoleConflict)
			return
		}
	}
	resp := &stun.Message{Type: stun.BindingSuccess, TransactionID: m.TransactionID}
	resp.AddXORAddr(stun.AttrXORMappedAddress, from)
	out := resp.Marshal(nil, []byte(g.local.pwd), true)
	a.writeBase(now, base, out, from, tcp)
	prio, _ := m.Uint32(stun.AttrPriority)
	useCand := m.Has(stun.AttrUseCandidate) && !a.controlling
	if g.remote.pwd == "" {
		if len(g.pendingTriggers) < maxTriggered {
			g.pendingTriggers = append(g.pendingTriggers, pendingTrigger{base, from, prio, useCand, nil, now})
		}
		return
	}
	p := a.learnFromRequest(now, g, base, from, prio, useCand, nil)
	if p != nil {
		p.st.RequestsReceived++
		p.st.ResponsesSent++
	}
}

// learnFromRequest handles the pair side of an authenticated request:
// peer-reflexive remote, triggered check, nomination.
func (a *Agent) learnFromRequest(now time.Time, g *generation, base *localCand, from netip.AddrPort, prio uint32, useCand bool, _ *streamConn) *pair {
	var rc *remoteCand
	for _, r := range g.remotes {
		if r.addr == from && r.c.Protocol == base.protocol() {
			rc = r
			break
		}
	}
	if rc == nil {
		if base.tcpActive {
			return nil // requests on our active TCP connections come from known passive remotes
		}
		if len(g.remotes) >= a.lim.MaxRemoteCandidates {
			return nil
		}
		if prio == 0 {
			prio = priority(prefPrflx, 0)
		}
		c := Candidate{
			Foundation: foundation(PeerReflexive, "udp", from.Addr(), ""), Component: componentRTP, Protocol: "udp",
			Priority: prio, Addr: from, Type: PeerReflexive,
		}
		rc = &remoteCand{c: c, addr: from}
		g.remotes = append(g.remotes, rc)
		for _, l := range a.bases {
			if l != base {
				continue
			}
			a.addPair(g, l, rc)
		}
	}
	p := findPair(g, base, from)
	if p == nil {
		p = a.addPair(g, base, rc)
		if p == nil {
			return nil
		}
	}
	p.remoteValidated = true
	p.lastRecv = now
	p.lastConsent = now
	if a.state == StateNew {
		a.setState(StateChecking)
	}
	switch p.state {
	case pairFrozen, pairWaiting, pairFailed:
		if p.state == pairFailed && p.consentLost {
			break
		}
		p.state = pairWaiting
		a.trigger(p)
	case pairSucceeded:
		if useCand {
			a.nominate(now, p)
		}
	}
	if useCand && p.state != pairSucceeded {
		p.nominateOnSuccess = true
	}
	return p
}

func (a *Agent) trigger(p *pair) {
	for _, q := range a.triggered {
		if q == p {
			return
		}
	}
	if len(a.triggered) < maxTriggered {
		a.triggered = append(a.triggered, p)
	}
}

func (a *Agent) respondError(now time.Time, base *localCand, m *stun.Message, from netip.AddrPort, tcp *pair, g *generation, code int) {
	resp := &stun.Message{Type: stun.BindingError, TransactionID: m.TransactionID}
	resp.AddErrorCode(code, "Role Conflict")
	a.writeBase(now, base, resp.Marshal(nil, []byte(g.local.pwd), true), from, tcp)
}

func (a *Agent) switchRole(controlling bool) {
	if a.controlling == controlling {
		return
	}
	a.controlling = controlling
	a.recomputePriorities()
	a.emit(Event{Kind: EventRoleConflict, Controlling: controlling})
}

func (a *Agent) handleCheckResponse(now time.Time, p *pair, base *localCand, m *stun.Message, raw []byte, from netip.AddrPort) {
	if p == nil || p.tx == nil || p.tx.id != m.TransactionID {
		return
	}
	if !m.CheckIntegrity(raw, []byte(p.gen.remote.pwd)) {
		a.dropped++
		return
	}
	tx := p.tx
	delete(a.txs, tx.id)
	p.tx = nil
	// Non-symmetric responses fail the check (RFC 8445 7.2.5.2.1).
	if from != p.remote.addr || base != p.local {
		if !tx.consent {
			a.failPair(p)
		}
		return
	}
	p.lastRecv = now
	if m.Type.Class() == stun.ClassError {
		code, _, _ := m.ErrorCode()
		if code == stun.CodeRoleConflict && !tx.consent {
			// Switch to the role the peer did not claim and retry.
			a.switchRole(!a.controlling)
			p.state = pairWaiting
			a.trigger(p)
			return
		}
		if !tx.consent {
			a.failPair(p)
		}
		return
	}
	p.st.ResponsesRecv++
	if mapped, ok := m.XORAddr(stun.AttrXORMappedAddress); ok && p.shown == nil && p.local.sock != nil && p.local.relay == nil {
		mapped = netip.AddrPortFrom(mapped.Addr().Unmap(), mapped.Port())
		if mapped != p.local.base {
			p.shown = a.reflexiveLocal(p.local, mapped)
		}
	}
	if tx.tries <= 1 {
		// Retransmitted requests give ambiguous samples (Karn): the
		// last unambiguous one stays current. A loopback answer can
		// measure 0 on coarse clocks (Windows ticks): still a sample.
		p.rtt = max(now.Sub(tx.sent), 0)
		p.st.RTTMeasured = true
		p.st.TotalRTT += p.rtt
		p.st.RTTMeasurements++
	}
	p.lastConsent = now
	p.consentLost = false
	if tx.consent {
		return
	}
	wasSucceeded := p.state == pairSucceeded
	p.state = pairSucceeded
	if p.consentNext.IsZero() {
		p.consentNext = now.Add(a.consentDelay())
	}
	if p.gen.firstSuccess.IsZero() {
		p.gen.firstSuccess = now
	}
	if !wasSucceeded {
		// Unfreeze pairs with the same foundation.
		for _, q := range p.gen.pairs {
			if q.state == pairFrozen && q.foundation == p.foundation {
				q.state = pairWaiting
			}
		}
	}
	if tx.useCand && a.controlling {
		a.selectPair(now, p)
		return
	}
	if p.nominateOnSuccess && !a.controlling {
		a.nominate(now, p)
	}
}

// reflexiveLocal returns the published srflx candidate with address mapped
// on base's socket, or a new (unpublished) prflx candidate (RFC 8445
// 7.2.5.3.1).
func (a *Agent) reflexiveLocal(base *localCand, mapped netip.AddrPort) *localCand {
	for _, l := range a.published {
		if l.sock == base.sock && l.c.Type == ServerReflexive && l.c.Addr == mapped {
			return l
		}
	}
	c := base.c
	c.Type = PeerReflexive
	c.Host = ""
	c.Addr = mapped
	c.Priority = priority(prefPrflx, base.localPref)
	c.Foundation = foundation(PeerReflexive, "udp", base.base.Addr(), "")
	c.RelAddr = base.base
	if a.hideAddrs() {
		c.RelAddr = netip.AddrPort{}
	}
	return &localCand{c: c, base: base.base, sock: base.sock, localPref: base.localPref, published: true}
}

// nominate records a nomination on the controlled side (or a completed
// USE-CANDIDATE check on the controlling side) and selects the pair.
func (a *Agent) nominate(now time.Time, p *pair) {
	if p.state != pairSucceeded {
		p.nominateOnSuccess = true
		return
	}
	a.selectPair(now, p)
}

func (a *Agent) selectPair(now time.Time, p *pair) {
	p.nominated = true
	p.nominating = false
	if a.selected == p {
		return
	}
	// Controlled side: accept a newer nomination only if it is the
	// current generation or better (libwebrtc switches on any
	// nomination).
	a.selected = p
	if p.gen == a.cur && a.old != nil {
		a.dropGeneration(a.old, nil)
		a.old = nil
	}
	if p.consentNext.IsZero() {
		p.consentNext = now.Add(a.consentDelay())
	}
	p.lastRecv = now
}

// selectionLost is called when the selected pair failed.
func (a *Agent) selectionLost() {
	// The controlling side nominates another valid pair in pollChecks;
	// the controlled side waits for a nomination. Failure is decided in
	// updateState.
}

func (a *Agent) consentDelay() time.Duration {
	f := 0.8 + 0.4*a.rng.Float64()
	return time.Duration(float64(consentInterval) * f)
}

// ---- outbound ----

// writeBase sends a STUN message from a base to a remote address.
func (a *Agent) writeBase(now time.Time, base *localCand, b []byte, to netip.AddrPort, tcp *pair) bool {
	switch {
	case tcp != nil:
		if tcp.tcp == nil {
			return false
		}
		framed, ok := frame4571(b)
		if !ok {
			return false
		}
		return tcp.tcp.write(framed)
	case base.relay != nil:
		r := base.relay
		wire, err := r.client.SendTo(now, b, to)
		if err != nil {
			return false
		}
		// SendTo may have queued CreatePermission/ChannelBind requests
		// (and then the indication behind them).
		out, _ := r.client.Poll(now)
		for _, w := range out {
			a.writeRelayServer(r, w)
		}
		if wire != nil {
			a.writeRelayServer(r, wire)
		}
		return true
	case base.sock != nil:
		if base.sock.closed {
			return false
		}
		_, err := base.sock.conn.WriteTo(b, to)
		return err == nil
	}
	return false
}

func (a *Agent) writePair(now time.Time, p *pair, b []byte) bool {
	if p.local.tcpActive {
		if p.tcp == nil {
			return false
		}
		framed, ok := frame4571(b)
		if !ok {
			return false
		}
		return p.tcp.write(framed)
	}
	ok := a.writeBase(now, p.local, b, p.remote.addr, nil)
	if ok {
		p.lastSend = now
	}
	return ok
}

// sendCheck starts a new connectivity check transaction on p.
func (a *Agent) sendCheck(now time.Time, p *pair, useCand bool) {
	g := p.gen
	if g.remote.pwd == "" {
		return
	}
	if p.tx != nil {
		delete(a.txs, p.tx.id)
	}
	tx := &checkTx{useCand: useCand}
	a.buildCheck(p, tx)
	p.tx = tx
	a.txs[tx.id] = txRef{pair: p}
	wasValid := p.state == pairSucceeded
	if !wasValid {
		// A nomination check on a valid pair keeps it valid (and in use).
		p.state = pairInProgress
	}
	if p.local.tcpActive && p.tcp == nil {
		if !p.tcpDialing {
			if a.tcpDials >= maxTCPDials || !a.charge(rtc.ResSockets) {
				if !wasValid {
					p.state = pairWaiting
				}
				delete(a.txs, tx.id)
				p.tx = nil
				return
			}
			a.sockets++
			a.tcpDials++
			p.tcpDialing = true
			id := a.id()
			a.dials[id] = p
			a.dial(id, false, p.remote.addr, "")
		}
		tx.deadline = now.Add(dialTimeout + checkFinalWait)
		return // sent when the connection is up
	}
	a.transmit(now, p, tx)
}

func (a *Agent) buildCheck(p *pair, tx *checkTx) {
	g := p.gen
	m := stun.New(stun.BindingRequest)
	tx.id = m.TransactionID
	m.AddString(stun.AttrUsername, g.remote.ufrag+":"+g.local.ufrag)
	pref := prefPrflx
	if p.local.tcpActive {
		pref = prefPrflxTCP
	}
	m.AddUint32(stun.AttrPriority, priority(pref, p.local.localPref))
	if a.controlling {
		m.AddUint64(stun.AttrICEControlling, a.tieBreaker)
	} else {
		m.AddUint64(stun.AttrICEControlled, a.tieBreaker)
	}
	if tx.useCand {
		m.AddFlag(stun.AttrUseCandidate)
	}
	tx.raw = m.Marshal(nil, []byte(g.remote.pwd), true)
}

func (a *Agent) transmit(now time.Time, p *pair, tx *checkTx) {
	tx.sent = now
	tx.tries = 1
	tx.rto = checkRTO
	tx.next = now.Add(tx.rto)
	if p.local.tcpActive {
		// Reliable transport: no retransmissions.
		tx.next = time.Time{}
		tx.deadline = now.Add(checkFinalWait * 4)
	} else if tx.consent {
		tx.next = time.Time{} // consent: a fresh request every interval instead
		tx.deadline = now.Add(consentFastRetry * 3)
	} else {
		total, r := time.Duration(0), checkRTO
		for i := 1; i < checkTransmits; i++ {
			total += r
			r = min(2*r, checkRTOMax)
		}
		tx.deadline = now.Add(total + checkFinalWait)
	}
	if tx.consent {
		p.st.ConsentRequestsSent++
	} else {
		p.st.RequestsSent++
	}
	a.writePair(now, p, tx.raw)
	a.lastCheck = now
}

// pollChecks paces new checks at Ta, retransmits and times out checks, and
// nominates on the controlling side.
func (a *Agent) pollChecks(now time.Time, soon func(time.Time)) {
	for _, g := range []*generation{a.cur, a.old} {
		if g == nil {
			continue
		}
		for _, p := range g.pairs {
			tx := p.tx
			if tx == nil {
				continue
			}
			if !now.Before(tx.deadline) {
				delete(a.txs, tx.id)
				p.tx = nil
				if !tx.consent {
					a.failPair(p)
				}
				continue
			}
			if !tx.next.IsZero() && !now.Before(tx.next) {
				if tx.tries < checkTransmits {
					tx.tries++
					tx.rto = min(2*tx.rto, checkRTOMax)
					tx.next = now.Add(tx.rto)
					if tx.tries == checkTransmits {
						tx.next = time.Time{}
					}
					if tx.consent {
						p.st.ConsentRequestsSent++
					} else {
						p.st.RequestsSent++
					}
					a.writePair(now, p, tx.raw)
				} else {
					tx.next = time.Time{}
				}
			}
			soon(tx.next)
			soon(tx.deadline)
		}
	}
	a.maybeNominate(now, soon)
	g := a.cur
	if g.remote.pwd == "" {
		return
	}
	ta := a.lim.ICECheckInterval
	if !a.lastCheck.IsZero() && now.Sub(a.lastCheck) < ta {
		if a.hasPendingCheck(g) {
			soon(a.lastCheck.Add(ta))
		}
		return
	}
	// Triggered checks first, then the highest-priority waiting pair, then
	// unfreeze.
	for len(a.triggered) > 0 {
		p := a.triggered[0]
		a.triggered = a.triggered[1:]
		if p.state == pairFailed && p.consentLost || p.gen != a.cur && p.gen != a.old {
			continue
		}
		if p.tx != nil && !p.tx.consent && !(p.nominating && !p.tx.useCand) {
			continue // already checking
		}
		a.sendCheck(now, p, p.nominating)
		if a.hasPendingCheck(g) {
			soon(now.Add(ta))
		}
		return
	}
	var pick *pair
	for _, p := range g.pairs {
		if p.state == pairWaiting {
			pick = p
			break
		}
	}
	if pick == nil {
		for _, p := range g.pairs {
			if p.state == pairFrozen {
				pick = p
				break
			}
		}
	}
	if pick != nil {
		a.sendCheck(now, pick, false)
		if a.hasPendingCheck(g) {
			soon(now.Add(ta))
		}
	}
}

func (a *Agent) hasPendingCheck(g *generation) bool {
	if len(a.triggered) > 0 {
		return true
	}
	for _, p := range g.pairs {
		if p.state == pairWaiting || p.state == pairFrozen {
			return true
		}
	}
	return false
}

// maybeNominate runs regular nomination on the controlling side: the best
// valid pair is nominated once no better pair is pending, or after
// nominationWait from the first success.
func (a *Agent) maybeNominate(now time.Time, soon func(time.Time)) {
	if !a.controlling {
		return
	}
	g := a.cur
	if a.selected != nil && a.selected.gen == g && !a.selected.consentLost {
		return
	}
	for _, p := range g.pairs {
		if p.nominating {
			return // a USE-CANDIDATE check is under way
		}
	}
	var best *pair
	for _, p := range g.pairs {
		if p.valid() {
			best = p // pairs are sorted by priority
			break
		}
	}
	if best == nil {
		return
	}
	betterPending := false
	for _, p := range g.pairs {
		if p == best {
			break
		}
		if p.state == pairWaiting || p.state == pairFrozen || p.state == pairInProgress {
			betterPending = true
		}
	}
	if betterPending && now.Before(g.firstSuccess.Add(nominationWait)) {
		soon(g.firstSuccess.Add(nominationWait))
		return
	}
	best.nominating = true
	a.trigger(best)
	soon(now)
}

// pollConsent sends consent checks (RFC 7675) on the pair in use and
// expires consent after 30 s without a response. Up to two backup valid
// pairs get a check every 15 s so a failover finds them with fresh
// consent.
func (a *Agent) pollConsent(now time.Time, soon func(time.Time)) {
	p := a.sendPair()
	if p == nil {
		return
	}
	if p.lastConsent.IsZero() {
		p.lastConsent = now
	}
	if now.Sub(p.lastConsent) >= consentExpiry {
		p.consentLost = true
		a.warn("ice: consent to send expired on the selected candidate pair")
		a.failPair(p)
		return
	}
	soon(p.lastConsent.Add(consentExpiry))
	if p.consentNext.IsZero() {
		p.consentNext = now.Add(a.consentDelay())
	}
	// Quiet for half the disconnect timeout (no media, no peer checks) or
	// a response overdue: probe every second so a live peer refreshes the
	// receive time before the disconnect timeout.
	due := p.consentNext
	quiet := p.lastRecv.Add(disconnectTimeout / 2)
	if overdue := p.lastConsent.Add(consentInterval); overdue.Before(quiet) {
		quiet = overdue
	}
	if quiet.Before(due) {
		due = quiet
		if fast := p.consentSent.Add(consentFastRetry); fast.After(due) {
			due = fast
		}
	}
	if !now.Before(due) {
		a.sendConsent(now, p)
		p.consentSent = now
		p.consentNext = now.Add(a.consentDelay())
		due = p.consentNext
		if q := now.Add(consentFastRetry); quiet.Before(due) && q.Before(due) {
			due = q
		}
	}
	soon(due)
	backups := 0
	for _, q := range a.cur.pairs {
		if q == p || !q.valid() || backups >= 2 {
			continue
		}
		backups++
		if q.consentNext.IsZero() || q.consentNext.Sub(now) > backupConsent {
			q.consentNext = now.Add(backupConsent)
		}
		if !now.Before(q.consentNext) {
			a.sendConsent(now, q)
			q.consentNext = now.Add(backupConsent)
		}
		soon(q.consentNext)
	}
}

func (a *Agent) sendConsent(now time.Time, p *pair) {
	if p.tx != nil {
		return
	}
	tx := &checkTx{consent: true}
	a.buildCheck(p, tx)
	p.tx = tx
	a.txs[tx.id] = txRef{pair: p}
	a.transmit(now, p, tx)
}

// updateState derives the connection state. The pair in use (the selected
// pair, or before nomination the best valid pair, as libwebrtc's
// controlled side does) is announced with EventSelectedPair when it
// changes.
func (a *Agent) updateState(now time.Time, soon func(time.Time)) {
	if a.state == StateClosed {
		return
	}
	g := a.cur
	p := a.sendPair()
	if p != a.announced {
		a.announced = p
		if p != nil {
			a.emit(Event{Kind: EventSelectedPair, Local: a.statsLocal(p.shownLocal()), Remote: p.remote.c})
		}
	}
	if p != nil {
		if p.lastRecv.IsZero() {
			p.lastRecv = now
		}
		if now.Sub(p.lastRecv) >= disconnectTimeout {
			a.setState(StateDisconnected)
			return
		}
		soon(p.lastRecv.Add(disconnectTimeout))
		if p.nominated && p.gen == g && a.gathering == GatheringComplete && !a.checksPending(g) {
			if a.state != StateConnected && a.state != StateCompleted {
				a.setState(StateConnected)
			}
			a.setState(StateCompleted)
		} else if a.state != StateCompleted || !p.nominated {
			a.setState(StateConnected)
		}
		return
	}
	if a.state == StateNew {
		return
	}
	// Nothing usable: failed once nothing can succeed any more.
	if a.checksPending(g) || a.gathering != GatheringComplete || len(a.mdnsWait) > 0 || a.tcpDials > 0 {
		if a.state == StateConnected || a.state == StateCompleted {
			a.setState(StateDisconnected)
		}
		return
	}
	if !g.everPaired && !g.remoteEnd {
		return
	}
	if !g.remoteEnd && now.Sub(g.lastRemoteAdd) < failGrace {
		if a.state == StateConnected || a.state == StateCompleted {
			a.setState(StateDisconnected)
		}
		soon(g.lastRemoteAdd.Add(failGrace))
		return
	}
	a.setState(StateFailed)
}

func (a *Agent) checksPending(g *generation) bool {
	if len(a.triggered) > 0 {
		return true
	}
	for _, p := range g.pairs {
		if p.state == pairWaiting || p.state == pairFrozen || p.state == pairInProgress {
			return true
		}
	}
	return false
}
