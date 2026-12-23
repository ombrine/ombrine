package rtp

// Simulcast stream identification on the receive side. A packet belongs to
// an RTP stream identified either by RID (RFC 8852: rid / repaired-rid
// header extensions, the standard way) or by SSRC alone (SDP munging with
// a=ssrc-group:SIM, as Webex and older Chromium-only pages do). The binder
// learns SSRC -> stream bindings from the extensions (senders stop
// including them once acknowledged) and keeps static ones from the SDP.

// Binding is what an SSRC was bound to.
type Binding struct {
	MID    string
	RID    string // "" for SSRC-signalled streams
	Layer  int    // simulcast layer index (SIM group order, or RID order), -1 unknown
	Repair bool   // RTX / repaired stream
	Static bool   // from the SDP
}

// StreamBinder maps SSRCs to RTP streams for one bundle. Not goroutine-safe
// (transport loop). Bounded by MaxDynamic learned bindings; static ones are
// bounded by the SDP limits of the caller.
type StreamBinder struct {
	MIDID, RIDID, RRIDID uint8 // negotiated extension ids (0 = not negotiated)
	MaxDynamic           int   // cap on learned bindings (default 32, rtc.Limits.MaxUnsignalledSSRCs)
	// RIDLayers maps a MID's RIDs to layer indices (from a=simulcast order).
	RIDLayers map[string]map[string]int

	bySSRC  map[uint32]Binding
	dynamic []uint32 // learned SSRCs, oldest first (FIFO eviction)
}

// AddStatic binds an SSRC from the SDP (a=ssrc lines, a=ssrc-group:SIM
// layer order, a=ssrc-group:FID for RTX with Repair set).
func (b *StreamBinder) AddStatic(ssrc uint32, bnd Binding) {
	if b.bySSRC == nil {
		b.bySSRC = make(map[uint32]Binding)
	}
	bnd.Static = true
	b.bySSRC[ssrc] = bnd
}

// Remove forgets an SSRC (BYE, or the SDP removed it).
func (b *StreamBinder) Remove(ssrc uint32) {
	delete(b.bySSRC, ssrc)
	for i, s := range b.dynamic {
		if s == ssrc {
			b.dynamic = append(b.dynamic[:i], b.dynamic[i+1:]...)
			break
		}
	}
}

// Lookup returns the binding of h's SSRC, learning or updating it from the
// MID/RID/repaired-RID extensions. ok is false for an SSRC that is neither
// signalled nor identified by extensions. A static binding is never
// overridden by extensions (an SDP-signalled SSRC keeps its stream).
func (b *StreamBinder) Lookup(h *Header) (Binding, bool) {
	if bnd, ok := b.bySSRC[h.SSRC]; ok && bnd.Static {
		return bnd, true
	}
	var mid, rid []byte
	repair := false
	if b.MIDID != 0 {
		if v := TrimSDES(h.GetExtension(b.MIDID)); ValidMID(v) {
			mid = v
		}
	}
	if b.RIDID != 0 {
		if v := TrimSDES(h.GetExtension(b.RIDID)); ValidRID(v) {
			rid = v
		}
	}
	if b.RRIDID != 0 {
		if v := TrimSDES(h.GetExtension(b.RRIDID)); ValidRID(v) {
			rid, repair = v, true
		}
	}
	cur, known := b.bySSRC[h.SSRC]
	if mid == nil && rid == nil {
		return cur, known
	}
	if known && (mid == nil || string(mid) == cur.MID) && (rid == nil || string(rid) == cur.RID) && repair == cur.Repair {
		return cur, true
	}
	nb := Binding{Layer: -1, Repair: repair}
	if known {
		nb.MID, nb.RID = cur.MID, cur.RID
	}
	if mid != nil {
		nb.MID = string(mid)
	}
	if rid != nil {
		nb.RID = string(rid)
		if m, ok := b.RIDLayers[nb.MID]; ok {
			if l, ok := m[nb.RID]; ok {
				nb.Layer = l
			}
		}
	}
	if b.bySSRC == nil {
		b.bySSRC = make(map[uint32]Binding)
	}
	if !known {
		max := b.MaxDynamic
		if max <= 0 {
			max = 32
		}
		if len(b.dynamic) >= max {
			delete(b.bySSRC, b.dynamic[0])
			b.dynamic = b.dynamic[1:]
		}
		b.dynamic = append(b.dynamic, h.SSRC)
	}
	b.bySSRC[h.SSRC] = nb
	return nb, true
}

// SSRCOf returns the SSRC currently bound to (mid, rid, repair), if any.
func (b *StreamBinder) SSRCOf(mid, rid string, repair bool) (uint32, bool) {
	for s, bnd := range b.bySSRC {
		if bnd.MID == mid && bnd.RID == rid && bnd.Repair == repair {
			return s, true
		}
	}
	return 0, false
}
