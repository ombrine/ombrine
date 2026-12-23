package post

import (
	"fmt"
	"math/rand"
	"sync"
	"testing"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// rowsTask is one call of a Rows schedule.
type rowsTask struct {
	kind, idx, p int // kind 0 LoopFilterV, 1 LoopFilterH, 2 CdefDirections, 3 Cdef, 4 Restore
	deps         []int
}

// rowsTasks returns the calls of a frame with their documented
// prerequisites (indices into the returned slice, always earlier ones).
func rowsTasks(r *Rows) []rowsTask {
	nb, np := r.NumBands, r.NumPlanes()
	var ts []rowsTask
	id := map[[3]int]int{}
	add := func(kind, idx, p int, deps ...[3]int) {
		var d []int
		for _, k := range deps {
			if i, ok := id[k]; ok {
				d = append(d, i)
			}
		}
		id[[3]int{kind, idx, p}] = len(ts)
		ts = append(ts, rowsTask{kind, idx, p, d})
	}
	for p := 0; p < np; p++ {
		for b := 0; b < nb; b++ {
			add(0, b, p)
		}
		for b := 0; b < nb; b++ {
			add(1, b, p, [3]int{0, b - 1, p}, [3]int{0, b, p})
		}
	}
	for b := 0; b < nb; b++ {
		add(2, b, 0, [3]int{1, b, 0}, [3]int{1, b + 1, 0})
	}
	for p := 0; p < np; p++ {
		for b := 0; b < nb; b++ {
			add(3, b, p, [3]int{2, b, 0}, [3]int{1, b, p}, [3]int{1, b + 1, p})
		}
		for s := 0; s < r.NumStripes; s++ {
			add(4, s, p, [3]int{3, s - 1, p}, [3]int{3, s, p})
		}
	}
	return ts
}

func runRowsTask(r *Rows, w int, t rowsTask) {
	switch t.kind {
	case 0:
		r.LoopFilterV(t.idx, t.p)
	case 1:
		r.LoopFilterH(t.idx, t.p)
	case 2:
		r.CdefDirections(w, t.idx)
	case 3:
		r.Cdef(w, t.idx, t.p)
	default:
		r.Restore(w, t.idx, t.p)
	}
}

// TestRowsMatchApply runs the band filters in random dependency-respecting
// orders, serially and on several goroutines, and compares with Apply.
func TestRowsMatchApply(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	cases := []genOpts{
		{w: 333, h: 290, bitDepth: 8, subX: 1, subY: 1, lf: true, cdef: true, lr: true, inter: true, seg: true},
		{w: 300, h: 257, bitDepth: 10, subX: 1, subY: 0, lf: true, cdef: true, lr: true, inter: true, deltaLF: true},
		{w: 200, h: 330, bitDepth: 12, lf: true, cdef: true, lr: true},
		{w: 180, h: 300, bitDepth: 10, subX: 1, subY: 1, mono: true, cdef: true, lr: true, lrType: RESTORE_SGRPROJ},
		{w: 64, h: 70, bitDepth: 8, subX: 1, subY: 1, lf: true, cdef: true, lr: true, inter: true},
		{w: 520, h: 136, bitDepth: 8, subX: 1, subY: 1, lf: true, lr: true},
		{w: 130, h: 200, bitDepth: 8, subX: 1, subY: 1, cdef: true},
	}
	for i, o := range cases {
		f := genFrame(rng, o)
		name := fmt.Sprintf("case%d", i)
		a := cloneFrame(f)
		pa, sa, err := Apply(a)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		check := func(how string, pb [3][]uint16, sb [3]int) {
			t.Helper()
			for p := 0; p < f.NumPlanes; p++ {
				subX, subY := f.planeSub(p)
				w, h := round2(f.UpscaledWidth, subX), round2(f.FrameHeight, subY)
				for y := 0; y < h; y++ {
					for x := 0; x < w; x++ {
						if pa[p][y*sa[p]+x] != pb[p][y*sb[p]+x] {
							t.Fatalf("%s %s: plane %d (%d,%d) differs", name, how, p, x, y)
						}
					}
				}
			}
		}
		for round := 0; round < 4; round++ {
			// Serial, random ready task each step.
			b := cloneFrame(f)
			b.Cache = &Cache{}
			r, err := NewRows(b, 1)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			ts := rowsTasks(r)
			topo := randomTopo(rng, ts)
			for _, k := range topo {
				runRowsTask(r, 0, ts[k])
			}
			pb, sb := r.Planes()
			check(fmt.Sprintf("serial round %d", round), pb, sb)

			// Concurrent: 4 workers, each task waits for its deps.
			c := cloneFrame(f)
			c.Cache = &Cache{}
			const workers = 4
			r, err = NewRows(c, workers)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			ts = rowsTasks(r)
			doneCh := make([]chan struct{}, len(ts))
			for k := range doneCh {
				doneCh[k] = make(chan struct{})
			}
			topo = randomTopo(rng, ts)
			var mu sync.Mutex
			next := 0
			var wg sync.WaitGroup
			for w := 0; w < workers; w++ {
				wg.Add(1)
				go func(w int) {
					defer wg.Done()
					for {
						// Hand out tasks in a topological order, so a
						// waiting task only waits for running ones.
						mu.Lock()
						if next >= len(ts) {
							mu.Unlock()
							return
						}
						k := topo[next]
						next++
						mu.Unlock()
						for _, d := range ts[k].deps {
							<-doneCh[d]
						}
						runRowsTask(r, w, ts[k])
						close(doneCh[k])
					}
				}(w)
			}
			wg.Wait()
			pc, sc := r.Planes()
			check(fmt.Sprintf("concurrent round %d", round), pc, sc)
		}
	}
}

// randomTopo returns a random order of ts that respects the deps.
func randomTopo(rng *rand.Rand, ts []rowsTask) []int {
	done := make([]bool, len(ts))
	var out []int
	for len(out) < len(ts) {
		var ready []int
		for k, tk := range ts {
			if done[k] {
				continue
			}
			ok := true
			for _, d := range tk.deps {
				ok = ok && done[d]
			}
			if ok {
				ready = append(ready, k)
			}
		}
		k := ready[rng.Intn(len(ready))]
		done[k] = true
		out = append(out, k)
	}
	return out
}

func TestRowsRejectsSuperres(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	f := genFrame(rng, genOpts{w: 260, h: 200, upW: 390, bitDepth: 8, subX: 1, subY: 1, lf: true})
	if _, err := NewRows(f, 2); err == nil {
		t.Fatal("NewRows accepted a superres frame")
	}
}
