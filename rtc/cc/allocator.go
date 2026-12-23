package cc

import "sort"

// Bitrate allocation across the senders of one transport and across the
// simulcast layers of each video sender, after libwebrtc's BitrateAllocator
// and SimulcastRateAllocator: audio first (its minimum always), then each
// video stream's lowest layer minimum in priority order, then the rest
// shared by priority up to each stream's maximum; inside a stream, layers
// are enabled bottom-up while their minimum fits (with hysteresis before
// re-enabling one), lower layers get their target, the top active layer
// gets the remainder up to its maximum.

// Screen-content and camera hysteresis for re-enabling a layer (libwebrtc:
// 1.35 for screenshare, none for camera video).
const (
	screenHysteresis = 1.35
	cameraHysteresis = 1.0
)

// LayerConfig is one simulcast layer (or the single layer of a stream).
type LayerConfig struct {
	MinBps, TargetBps, MaxBps int64
	Active                    bool // setParameters encodings[i].active
}

// StreamConfig is one sender.
type StreamConfig struct {
	ID       int
	Audio    bool
	Priority float64 // bitratePriority (default 1)
	// Audio streams: MinBps..MaxBps. Video: Layers (at least one).
	MinBps, MaxBps int64
	Layers         []LayerConfig
	Screen         bool
}

// StreamAllocation is one sender's share.
type StreamAllocation struct {
	ID     int
	Bps    int64
	Layers []int64 // per layer (0: paused)
}

// Allocation is the result of Allocate.
type Allocation struct {
	Streams []StreamAllocation
	// Limited reports that some active layer could not be enabled.
	Limited bool
}

// Allocator splits a Target across senders and simulcast layers by
// priority and min/max bitrate. Not goroutine-safe.
type Allocator struct {
	streams []StreamConfig
	enabled map[int][]bool // layer enabled state for hysteresis
}

// SetStreams replaces the stream configuration.
func (a *Allocator) SetStreams(s []StreamConfig) {
	a.streams = append(a.streams[:0], s...)
	if a.enabled == nil {
		a.enabled = make(map[int][]bool)
	}
	keep := make(map[int]bool, len(s))
	for _, st := range s {
		keep[st.ID] = true
		if len(a.enabled[st.ID]) != len(st.Layers) {
			a.enabled[st.ID] = make([]bool, len(st.Layers))
		}
	}
	for id := range a.enabled {
		if !keep[id] {
			delete(a.enabled, id)
		}
	}
}

// MaxTotal returns the sum of the streams' maximum bitrates (for
// Controller.SetMaxAllocated).
func (a *Allocator) MaxTotal() int64 {
	var t int64
	for _, s := range a.streams {
		t += streamMax(s)
	}
	return t
}

func streamMin(s StreamConfig) int64 {
	if s.Audio {
		return s.MinBps
	}
	for _, l := range s.Layers {
		if l.Active {
			return l.MinBps
		}
	}
	return 0
}

func streamMax(s StreamConfig) int64 {
	if s.Audio {
		return s.MaxBps
	}
	var m int64
	top := -1
	for i, l := range s.Layers {
		if l.Active {
			top = i
		}
	}
	for i, l := range s.Layers {
		if !l.Active {
			continue
		}
		if i == top {
			m += l.MaxBps
		} else {
			m += l.TargetBps
		}
	}
	return m
}

func prio(s StreamConfig) float64 {
	if s.Priority <= 0 {
		return 1
	}
	return s.Priority
}

// Allocate distributes target bits per second.
func (a *Allocator) Allocate(target int64) Allocation {
	if target < 0 {
		target = 0
	}
	n := len(a.streams)
	share := make([]int64, n)
	left := target
	// Audio minimums are always granted.
	for i, s := range a.streams {
		if s.Audio {
			share[i] = s.MinBps
			left -= s.MinBps
		}
	}
	// Video minimums by priority (highest first); a stream whose minimum
	// does not fit is paused.
	order := make([]int, 0, n)
	for i, s := range a.streams {
		if !s.Audio {
			order = append(order, i)
		}
	}
	sort.SliceStable(order, func(x, y int) bool { return prio(a.streams[order[x]]) > prio(a.streams[order[y]]) })
	var live []int
	for _, i := range order {
		m := streamMin(a.streams[i])
		if m <= 0 || m > left {
			continue
		}
		share[i] = m
		left -= m
		live = append(live, i)
	}
	// Remaining shared by priority up to each stream's maximum (water
	// filling).
	for left > 0 && len(live) > 0 {
		var psum float64
		for _, i := range live {
			psum += prio(a.streams[i])
		}
		var next []int
		given := int64(0)
		for _, i := range live {
			room := streamMax(a.streams[i]) - share[i]
			if room <= 0 {
				continue
			}
			add := int64(float64(left) * prio(a.streams[i]) / psum)
			if add >= room {
				add = room
			} else {
				next = append(next, i)
			}
			share[i] += add
			given += add
		}
		left -= given
		if given == 0 {
			break
		}
		live = next
	}
	// Leftover to audio up to its maximum.
	for i, s := range a.streams {
		if s.Audio && left > 0 {
			add := min(left, s.MaxBps-share[i])
			if add > 0 {
				share[i] += add
				left -= add
			}
		}
	}
	var out Allocation
	for i, s := range a.streams {
		sa := StreamAllocation{ID: s.ID, Bps: share[i]}
		if !s.Audio {
			var limited bool
			sa.Layers, limited = a.distribute(s, share[i])
			out.Limited = out.Limited || limited
			sa.Bps = 0
			for _, l := range sa.Layers {
				sa.Bps += l
			}
		}
		out.Streams = append(out.Streams, sa)
	}
	return out
}

// distribute splits a stream's share across its layers.
func (a *Allocator) distribute(s StreamConfig, total int64) ([]int64, bool) {
	layers := make([]int64, len(s.Layers))
	en := a.enabled[s.ID]
	if len(en) != len(s.Layers) {
		en = make([]bool, len(s.Layers))
		if a.enabled != nil {
			a.enabled[s.ID] = en
		}
	}
	hyst := cameraHysteresis
	if s.Screen {
		hyst = screenHysteresis
	}
	left := total
	top := -1
	limited := false
	first := true
	for i, l := range s.Layers {
		if !l.Active {
			en[i] = false
			continue
		}
		need := float64(l.MinBps)
		if !en[i] && !first {
			need *= hyst
		}
		if total == 0 || float64(left) < need {
			limited = true
			for j := i; j < len(s.Layers); j++ {
				en[j] = false
			}
			break
		}
		first = false
		alloc := min(left, l.TargetBps)
		layers[i] = alloc
		left -= alloc
		en[i] = true
		top = i
	}
	if top >= 0 && left > 0 {
		add := min(left, s.Layers[top].MaxBps-layers[top])
		if add > 0 {
			layers[top] += add
		}
	}
	return layers, limited
}
