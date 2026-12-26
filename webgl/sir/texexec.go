package sir

// Texture instructions: build a TexQuery batch (projection, implicit-LOD
// derivatives across quads, LOD 0 in the vertex stage) and call the
// bound Texture, once per distinct sampler slot among the active lanes.

func (m *Machine) texOp(t *xtex, exec uint64, partial bool) {
	nl := m.nl
	q := &m.tq
	z, zi := m.tzero[:nl], m.tzi[:nl]
	// Set every field (no struct reset: TexQuery is large).
	q.Kind, q.Type, q.N, q.Vertex, q.HasOff = t.op.Kind, t.typ, nl, m.stage == Vertex, t.op.HasOff
	for k := 0; k < 3; k++ {
		q.Offset[k] = int32(t.op.Offset[k])
		q.Coord[k], q.ICoord[k], q.DPdx[k], q.DPdy[k] = z, zi, z, z
	}
	q.Ref, q.Lod, q.ILod = z, z, zi
	dims := t.shape.dims
	integer := t.shape.integer || t.op.Kind == TexSize
	switch t.op.Kind {
	case TexSize:
		q.ILod = m.ir(t.lod)
	case TexFetch:
		for k := 0; k < dims && k < t.ncoord; k++ {
			q.ICoord[k] = m.ir(t.coord[k])
		}
		q.ILod = m.ir(t.lod)
	default:
		if t.op.Proj && t.ncoord > dims {
			w := m.fr(t.coord[t.ncoord-1])
			for k := 0; k < dims; k++ {
				c, d := m.fr(t.coord[k]), m.tcrd[k][:nl]
				c, w := c[:len(d)], w[:len(d)]
				for i := range d {
					d[i] = c[i] / w[i]
				}
				q.Coord[k] = d
			}
			if t.ref >= 0 {
				r, d := m.fr(t.ref), m.tref[:nl]
				r, w := r[:len(d)], w[:len(d)]
				for i := range d {
					d[i] = r[i] / w[i]
				}
				q.Ref = d
			}
		} else {
			for k := 0; k < dims && k < t.ncoord; k++ {
				q.Coord[k] = m.fr(t.coord[k])
			}
			if t.ref >= 0 {
				q.Ref = m.fr(t.ref)
			}
		}
		switch t.op.Kind {
		case TexSampleBias, TexSampleLod:
			q.Lod = m.fr(t.lod)
		case TexSampleGrad:
			for k := 0; k < t.ngrad; k++ {
				q.DPdx[k], q.DPdy[k] = m.fr(t.dpdx[k]), m.fr(t.dpdy[k])
			}
		}
		if m.stage == Fragment && (t.op.Kind == TexSample || t.op.Kind == TexSampleBias) {
			for k := 0; k < t.shape.grad; k++ {
				m.derivRow(FDdx, m.tdx[k][:nl], q.Coord[k])
				m.derivRow(FDdy, m.tdy[k][:nl], q.Coord[k])
				q.DPdx[k], q.DPdy[k] = m.tdx[k][:nl], m.tdy[k][:nl]
			}
		}
	}
	for k := 0; k < 4; k++ {
		q.Out[k] = m.texF[k][:nl]
		q.OutI[k] = m.texI[k][:nl]
	}
	if t.samp < 0 || t.sampS {
		slot := t.op.Sampler
		if t.sampS {
			slot += int(clampIdx(m.si[t.samp], uint32(t.op.SampCnt)))
		}
		m.callTex(slot, exec, integer)
		m.texResults(t, exec, partial, false, integer)
		return
	}
	idx := m.ir(t.samp)
	cnt := uint32(t.op.SampCnt)
	done := uint64(0)
	for done != exec {
		// next lane not yet served picks the slot
		rest := exec &^ done
		i := 0
		for rest&(1<<uint(i)) == 0 {
			i++
		}
		s := clampIdx(idx[i], cnt)
		var sub uint64
		for l := i; l < nl; l++ {
			if rest&(1<<uint(l)) != 0 && clampIdx(idx[l], cnt) == s {
				sub |= 1 << uint(l)
			}
		}
		m.callTex(t.op.Sampler+int(s), sub, integer)
		m.texResults(t, sub, true, true, integer)
		done |= sub
	}
}

func (m *Machine) callTex(slot int, active uint64, integer bool) {
	q := &m.tq
	q.Active = active
	var tx Texture
	if slot >= 0 && slot < len(m.env.Textures) {
		tx = m.env.Textures[slot]
	}
	if tx != nil {
		tx.Sample(q)
		return
	}
	def := [4]int32{0, 0, 0, 1}
	if q.Kind == TexSize || q.Kind == TexFetch {
		def[3] = 0
	}
	for k := 0; k < 4; k++ {
		if integer {
			o := q.OutI[k]
			for i := range o {
				o[i] = def[k]
			}
		} else {
			o := q.Out[k]
			for i := range o {
				o[i] = float32(def[k])
			}
		}
	}
}

// texResults moves the query results into the destination rows: only the
// lanes in mask when the mask is partial and the destination needs
// blending (or when several sampler slots share the instruction), whole
// rows otherwise.
func (m *Machine) texResults(t *xtex, mask uint64, partial, multi, integer bool) {
	nl := m.nl
	for k := 0; k < 4; k++ {
		d := t.dst[k]
		if d < 0 {
			continue
		}
		whole := !multi && (!partial || !t.maskDst[k])
		if integer {
			dr, sr := m.vi[d:d+int32(nl)], m.texI[k][:nl]
			if whole {
				copy(dr, sr)
			} else {
				blendI(dr, sr, mask)
			}
		} else {
			dr, sr := m.vf[d:d+int32(nl)], m.texF[k][:nl]
			if whole {
				copy(dr, sr)
			} else {
				blendF(dr, sr, mask)
			}
		}
	}
}
