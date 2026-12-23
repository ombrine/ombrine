package vnet

import (
	"math/rand/v2"
	"sync"
	"time"
)

// LinkConfig describes the impairments of one direction of a link.
type LinkConfig struct {
	// Delay is the fixed one-way propagation delay.
	Delay time.Duration
	// Jitter adds a uniform random delay in [0, Jitter) per packet;
	// packets may overtake each other, as with netem.
	Jitter time.Duration
	// Loss is the probability a packet is dropped (0..1).
	Loss float64
	// Duplicate is the probability a packet is delivered twice.
	Duplicate float64
	// Reorder is the probability a packet is held back by ReorderDelay
	// (default 10 ms), letting later packets overtake it.
	Reorder      float64
	ReorderDelay time.Duration
	// BandwidthBps caps the rate (bits per second; 0 = unlimited). Packets
	// wait in a drop-tail queue of QueueBytes (default 64 KiB).
	BandwidthBps int64
	QueueBytes   int
	// MTU drops datagrams larger than this many payload bytes (0 = no
	// limit). UDP over vnet is never fragmented.
	MTU int
}

// LinkStats counts what one direction did.
type LinkStats struct {
	Sent         uint64 // packets offered
	Delivered    uint64 // deliveries scheduled (duplicates included)
	Lost         uint64 // dropped by Loss
	QueueDropped uint64 // dropped by the drop-tail queue
	MTUDropped   uint64 // dropped for exceeding the MTU
	Duplicated   uint64
	Bytes        uint64 // bytes delivered
}

// Hop is one direction of an impaired link. It schedules deliveries on the
// virtual clock. Goroutine-safe.
type Hop struct {
	clk *Clock

	mu        sync.Mutex
	cfg       LinkConfig
	rng       *rand.Rand
	busyUntil time.Time // when the serializer is free (bandwidth model)
	stats     LinkStats
}

// NewHop returns a link direction with cfg; seed makes the random
// impairments reproducible.
func NewHop(clk *Clock, cfg LinkConfig, seed uint64) *Hop {
	return &Hop{clk: clk, cfg: cfg, rng: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))}
}

// SetConfig changes the impairments from now on (packets in flight keep
// their schedule).
func (h *Hop) SetConfig(cfg LinkConfig) {
	h.mu.Lock()
	h.cfg = cfg
	h.mu.Unlock()
}

// Config returns the current impairments.
func (h *Hop) Config() LinkConfig {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cfg
}

// Stats returns the counters.
func (h *Hop) Stats() LinkStats {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.stats
}

// Send offers a packet of size bytes; deliver runs on the clock at the
// arrival time (twice when duplicated). It reports whether at least one
// delivery was scheduled.
func (h *Hop) Send(size int, deliver func()) bool {
	now := h.clk.Now()
	h.mu.Lock()
	cfg := h.cfg
	h.stats.Sent++
	if cfg.MTU > 0 && size > cfg.MTU {
		h.stats.MTUDropped++
		h.mu.Unlock()
		return false
	}
	depart := now
	if cfg.BandwidthBps > 0 {
		q := cfg.QueueBytes
		if q <= 0 {
			q = 64 << 10
		}
		start := now
		if h.busyUntil.After(now) {
			start = h.busyUntil
		}
		backlog := int64(start.Sub(now)) * cfg.BandwidthBps / 8 / int64(time.Second)
		if backlog+int64(size) > int64(q) {
			h.stats.QueueDropped++
			h.mu.Unlock()
			return false
		}
		tx := time.Duration(int64(size) * 8 * int64(time.Second) / cfg.BandwidthBps)
		h.busyUntil = start.Add(tx)
		depart = h.busyUntil
	}
	if cfg.Loss > 0 && h.rng.Float64() < cfg.Loss {
		h.stats.Lost++
		h.mu.Unlock()
		return false
	}
	copies := 1
	if cfg.Duplicate > 0 && h.rng.Float64() < cfg.Duplicate {
		copies = 2
		h.stats.Duplicated++
	}
	var at [2]time.Time
	for i := 0; i < copies; i++ {
		d := cfg.Delay
		if cfg.Jitter > 0 {
			d += time.Duration(h.rng.Int64N(int64(cfg.Jitter)))
		}
		if cfg.Reorder > 0 && h.rng.Float64() < cfg.Reorder {
			rd := cfg.ReorderDelay
			if rd <= 0 {
				rd = 10 * time.Millisecond
			}
			d += rd
		}
		at[i] = depart.Add(d)
	}
	h.stats.Delivered += uint64(copies)
	h.stats.Bytes += uint64(copies * size)
	h.mu.Unlock()
	for i := 0; i < copies; i++ {
		h.clk.At(at[i], deliver)
	}
	return true
}

// Link is a bidirectional link: two Hops with independent random streams.
type Link struct {
	AB, BA *Hop
}

// NewLink returns a symmetric link with cfg in both directions.
func NewLink(clk *Clock, cfg LinkConfig, seed uint64) *Link {
	return &Link{AB: NewHop(clk, cfg, seed), BA: NewHop(clk, cfg, seed+1)}
}

// SetConfig changes both directions.
func (l *Link) SetConfig(cfg LinkConfig) {
	l.AB.SetConfig(cfg)
	l.BA.SetConfig(cfg)
}
