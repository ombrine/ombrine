package agent

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
)

// A minimal reader of pprof profiles (gzipped profile.proto) for the
// cpu_profile summary: flat and cumulative time per function. Bounded:
// at most 64 MiB decompressed, malformed input returns an error.

const maxProfileBytes = 64 << 20

type pbReader struct {
	b   []byte
	err error
}

var errPB = errors.New("malformed profile")

func (r *pbReader) varint() uint64 {
	var v uint64
	for shift := uint(0); shift < 64; shift += 7 {
		if len(r.b) == 0 {
			r.err = errPB
			return 0
		}
		c := r.b[0]
		r.b = r.b[1:]
		v |= uint64(c&0x7f) << shift
		if c < 0x80 {
			return v
		}
	}
	r.err = errPB
	return 0
}

// field reads the next key; wire types 0 (varint), 1 (64-bit), 2 (bytes), 5 (32-bit).
func (r *pbReader) field() (num int, wt int, v uint64, data []byte, ok bool) {
	if len(r.b) == 0 || r.err != nil {
		return 0, 0, 0, nil, false
	}
	key := r.varint()
	num, wt = int(key>>3), int(key&7)
	switch wt {
	case 0:
		v = r.varint()
	case 1:
		if len(r.b) < 8 {
			r.err = errPB
			return
		}
		r.b = r.b[8:]
	case 2:
		n := r.varint()
		if n > uint64(len(r.b)) {
			r.err = errPB
			return
		}
		data, r.b = r.b[:n], r.b[n:]
	case 5:
		if len(r.b) < 4 {
			r.err = errPB
			return
		}
		r.b = r.b[4:]
	default:
		r.err = errPB
		return
	}
	return num, wt, v, data, r.err == nil
}

// ints decodes a repeated integer field (packed or not).
func ints(wt int, v uint64, data []byte, dst []uint64) []uint64 {
	if wt == 0 {
		return append(dst, v)
	}
	if wt == 2 {
		pr := pbReader{b: data}
		for len(pr.b) > 0 && pr.err == nil && len(dst) < 1<<20 {
			dst = append(dst, pr.varint())
		}
	}
	return dst
}

type profSample struct {
	locs []uint64
	vals []int64
}

// summarizeProfile returns a "top" table of the profile.
func summarizeProfile(gz []byte, top int) (string, error) {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return "", err
	}
	raw, err := io.ReadAll(io.LimitReader(zr, maxProfileBytes+1))
	if err != nil {
		return "", err
	}
	if len(raw) > maxProfileBytes {
		return "", errors.New("profile too large")
	}
	return summarizeRaw(raw, top)
}

// summarizeRaw summarizes an uncompressed profile.proto message.
func summarizeRaw(raw []byte, top int) (string, error) {
	var strs []string
	var samples []profSample
	locFuncs := map[uint64][]uint64{} // location -> function ids (innermost first)
	funcName := map[uint64]int64{}
	var durationNs int64
	var sampleTypes [][2]int64
	r := pbReader{b: raw}
	for {
		num, wt, v, data, ok := r.field()
		if !ok {
			break
		}
		switch num {
		case 1: // sample_type
			var st [2]int64
			pr := pbReader{b: data}
			for {
				n, _, vv, _, ok := pr.field()
				if !ok {
					break
				}
				if n == 1 || n == 2 {
					st[n-1] = int64(vv)
				}
			}
			sampleTypes = append(sampleTypes, st)
		case 2: // sample
			var s profSample
			pr := pbReader{b: data}
			for {
				n, w, vv, d, ok := pr.field()
				if !ok {
					break
				}
				switch n {
				case 1:
					s.locs = ints(w, vv, d, s.locs)
				case 2:
					for _, x := range ints(w, vv, d, nil) {
						s.vals = append(s.vals, int64(x))
					}
				}
			}
			if len(samples) < 1<<20 {
				samples = append(samples, s)
			}
		case 4: // location
			var id uint64
			var fns []uint64
			pr := pbReader{b: data}
			for {
				n, _, vv, d, ok := pr.field()
				if !ok {
					break
				}
				switch n {
				case 1:
					id = vv
				case 4: // line
					lr := pbReader{b: d}
					for {
						ln, _, lv, _, ok := lr.field()
						if !ok {
							break
						}
						if ln == 1 {
							fns = append(fns, lv)
						}
					}
				}
			}
			locFuncs[id] = fns
		case 5: // function
			var id uint64
			var name int64
			pr := pbReader{b: data}
			for {
				n, _, vv, _, ok := pr.field()
				if !ok {
					break
				}
				switch n {
				case 1:
					id = vv
				case 2:
					name = int64(vv)
				}
			}
			funcName[id] = name
		case 6: // string_table
			if len(strs) < 1<<20 {
				strs = append(strs, string(data))
			}
		case 10: // duration_nanos
			durationNs = int64(v)
		}
		_ = wt
	}
	if r.err != nil {
		return "", r.err
	}
	str := func(i int64) string {
		if i >= 0 && i < int64(len(strs)) {
			return strs[i]
		}
		return "?"
	}
	vi := len(sampleTypes) - 1 // CPU profiles: [samples/count, cpu/nanoseconds]
	unit := ""
	if vi >= 0 {
		unit = str(sampleTypes[vi][1])
	}
	flat := map[string]int64{}
	cum := map[string]int64{}
	var total int64
	for _, s := range samples {
		if vi < 0 || vi >= len(s.vals) {
			continue
		}
		v := s.vals[vi]
		total += v
		seen := map[string]bool{}
		for i, loc := range s.locs {
			fns := locFuncs[loc]
			for j, f := range fns {
				name := str(funcName[f])
				if i == 0 && j == 0 {
					flat[name] += v
				}
				if !seen[name] {
					seen[name] = true
					cum[name] += v
				}
			}
		}
	}
	if total == 0 {
		return "No CPU samples were taken (the browser was idle).", nil
	}
	type kv struct {
		name string
		v    int64
	}
	sorted := func(m map[string]int64) []kv {
		out := make([]kv, 0, len(m))
		for k, v := range m {
			out = append(out, kv{k, v})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].v > out[j].v || out[i].v == out[j].v && out[i].name < out[j].name })
		if len(out) > top {
			out = out[:top]
		}
		return out
	}
	fmtV := func(v int64) string {
		if unit == "nanoseconds" {
			return time.Duration(v).Round(10 * time.Microsecond).String()
		}
		return fmt.Sprint(v)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Total sampled: %s over %s.\n", fmtV(total), time.Duration(durationNs).Round(time.Millisecond))
	fmt.Fprintf(&b, "Top %d by self time (flat):\n", top)
	for _, e := range sorted(flat) {
		fmt.Fprintf(&b, "  %6.2f%%  %10s  %s\n", 100*float64(e.v)/float64(total), fmtV(e.v), e.name)
	}
	fmt.Fprintf(&b, "Top %d by cumulative time:\n", top)
	for _, e := range sorted(cum) {
		fmt.Fprintf(&b, "  %6.2f%%  %10s  %s\n", 100*float64(e.v)/float64(total), fmtV(e.v), e.name)
	}
	return b.String(), nil
}
