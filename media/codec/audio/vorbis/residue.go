package vorbis

// residueScratch holds the reusable buffers of residue decode.
type residueScratch struct {
	classes []uint8
	entries []int32
	inter   []float32 // residue type 2 interleaved vector
	one     [1][]float32
	oneSkip [1]bool
}

// decodeResidue decodes residue r (spec 8.6) into vecs, one zeroed vector
// of n/2 lines per channel of the submap; skip marks the channels whose
// floor is unused ("do not decode"). An end of packet or an invalid
// codeword ends the decode with what was read so far (nominal).
func (s *setup) decodeResidue(br *bitReader, r *residue, vecs [][]float32, skip []bool, half int, sc *residueScratch) {
	if r.typ == 2 {
		ch := len(vecs)
		any := false
		for j := 0; j < ch; j++ {
			if !skip[j] {
				any = true
			}
		}
		if !any {
			return
		}
		n := ch * half
		if cap(sc.inter) < n {
			sc.inter = make([]float32, n)
		}
		buf := sc.inter[:n]
		clear(buf)
		sc.one[0] = buf
		sc.oneSkip[0] = false
		s.residueDecode(br, r, sc.one[:], sc.oneSkip[:], n, 1, sc)
		if ch == 1 {
			copy(vecs[0], buf)
			return
		}
		if ch == 2 {
			v0, v1 := vecs[0][:half], vecs[1][:half]
			b := buf[:2*half]
			for i := range v0 {
				v0[i] = b[2*i]
				v1[i] = b[2*i+1]
			}
			return
		}
		for j := 0; j < ch; j++ {
			v := vecs[j][:half]
			for i := range v {
				v[i] = buf[i*ch+j]
			}
		}
		return
	}
	s.residueDecode(br, r, vecs, skip, half, r.typ, sc)
}

// residueDecode is the format 0/1 packet decode; format 2 calls it with
// format 1 on the interleaved vector.
func (s *setup) residueDecode(br *bitReader, r *residue, vecs [][]float32, skip []bool, size, format int, sc *residueScratch) {
	begin, end := r.begin, r.end
	if begin > size {
		begin = size
	}
	if end > size {
		end = size
	}
	nread := end - begin
	if nread <= 0 {
		return
	}
	parts := nread / r.partSize
	if parts == 0 {
		return
	}
	cb := s.books[r.classbook]
	cpc := cb.dim
	ch := len(vecs)
	stride := parts + cpc
	if cap(sc.classes) < ch*stride {
		sc.classes = make([]uint8, ch*stride)
	}
	classes := sc.classes[:ch*stride]
	ncls := r.classifications
	for pass := 0; pass < r.passes; pass++ {
		for pc := 0; pc < parts; {
			if pass == 0 {
				for j := 0; j < ch; j++ {
					if skip[j] {
						continue
					}
					temp := cb.decode(br)
					if temp < 0 || temp >= r.partVals {
						return
					}
					row := classes[j*stride+pc : j*stride+pc+cpc]
					for i := cpc - 1; i >= 0; i-- {
						row[i] = uint8(temp % ncls)
						temp /= ncls
					}
				}
			}
			for i := 0; i < cpc && pc < parts; i++ {
				off := begin + pc*r.partSize
				for j := 0; j < ch; j++ {
					if skip[j] {
						continue
					}
					b := r.books[classes[j*stride+pc]][pass]
					if b < 0 {
						continue
					}
					if !s.books[b].decodePartition(br, format, vecs[j][off:off+r.partSize], sc) {
						return
					}
				}
				pc++
			}
		}
	}
}

// decodePartition adds one partition of VQ values to v (as libvorbis'
// vorbis_book_decodevs_add / decodev_add). It returns false at end of
// packet or on an invalid codeword.
func (cb *codebook) decodePartition(br *bitReader, format int, v []float32, sc *residueScratch) bool {
	n := len(v)
	dim := cb.dim
	if cb.used == 0 {
		return true // libvorbis: a book without entries adds nothing
	}
	if format == 0 {
		step := n / dim
		if cap(sc.entries) < step {
			sc.entries = make([]int32, step)
		}
		ent := sc.entries[:step]
		for i := range ent {
			e := cb.decode(br)
			if e < 0 {
				return false
			}
			ent[i] = int32(e)
		}
		for j, e := range ent {
			t := cb.vq[int(e)*dim : int(e)*dim+dim]
			for i := 0; i < dim; i++ {
				v[i*step+j] += t[i]
			}
		}
		return true
	}
	if dim == 2 && n&1 == 0 {
		for i := 0; i < n; i += 2 {
			e := cb.decode(br)
			if e < 0 {
				return false
			}
			t := cb.vq[e*2 : e*2+2]
			v[i] += t[0]
			v[i+1] += t[1]
		}
		return true
	}
	for i := 0; i < n; {
		e := cb.decode(br)
		if e < 0 {
			return false
		}
		t := cb.vq[e*dim : e*dim+dim]
		for j := 0; j < dim && i < n; j++ {
			v[i] += t[j]
			i++
		}
	}
	return true
}
