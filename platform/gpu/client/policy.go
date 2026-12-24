package client

import (
	"fmt"
	"strings"
	"time"

	"browser/platform/gpu/proto"
)

// lossKind classifies helper losses for the policy.
type lossKind int

const (
	lossCrash    lossKind = iota // the helper died (socket EOF, exit, protocol violation)
	lossHang                     // a deadline expired: the helper was killed
	lossReset                    // the driver reported a GPU reset
	lossSpawn                    // the helper did not start
	lossIdle                     // stopped after the last context closed (not a loss)
	lossShutdown                 // stopped by Shutdown (not a loss)
)

func (k lossKind) counts() bool { return k <= lossSpawn }

// Policy constants (Chrome-like).
const (
	lossWindow    = 60 * time.Second // losses counted over this window
	maxLosses     = 4                // this many losses in the window disable GPU for the session
	backoffBase   = 100 * time.Millisecond
	backoffMax    = 2 * time.Second
	clusterMerge  = 5 * time.Second // hangs/resets closer than this are one cluster
	clusterWindow = 2 * time.Minute
	maxClusters   = 2 // more clusters than this in the window block every site
	blockAllFor   = 5 * time.Minute
)

// policy decides when the helper may be (re)started and which sites may
// use it. It is not safe for concurrent use (the supervisor locks it).
type policy struct {
	now           func() time.Time
	losses        []time.Time
	disabled      string            // GPU disabled for the session: the reason
	sites         map[string]string // site -> reason it is blocked for the session
	clusters      []time.Time
	blockAllUntil time.Time
}

func newPolicy(now func() time.Time) policy {
	return policy{now: now, sites: map[string]string{}}
}

func trimBefore(ts []time.Time, cut time.Time) []time.Time {
	i := 0
	for i < len(ts) && ts[i].Before(cut) {
		i++
	}
	return append(ts[:0], ts[i:]...)
}

// loss records a helper loss. guiltySite is the registrable domain of the
// context found guilty of a hang or a GPU reset ("" if none).
func (p *policy) loss(k lossKind, guiltySite string) {
	if !k.counts() {
		return
	}
	t := p.now()
	p.losses = append(trimBefore(p.losses, t.Add(-lossWindow)), t)
	if len(p.losses) >= maxLosses && p.disabled == "" {
		p.disabled = fmt.Sprintf("GPU process lost %d times within %v", len(p.losses), lossWindow)
	}
	if k != lossHang && k != lossReset {
		return
	}
	if guiltySite != "" {
		what := "a GPU hang"
		if k == lossReset {
			what = "a GPU reset"
		}
		p.sites[guiltySite] = "site caused " + what
	}
	p.clusters = trimBefore(p.clusters, t.Add(-clusterWindow))
	if n := len(p.clusters); n == 0 || t.Sub(p.clusters[n-1]) > clusterMerge {
		p.clusters = append(p.clusters, t)
	}
	if len(p.clusters) > maxClusters {
		p.blockAllUntil = t.Add(blockAllFor)
	}
}

// disable turns GPU off for the session.
func (p *policy) disable(reason string) {
	if p.disabled == "" {
		p.disabled = reason
	}
}

// allowed reports whether site may open a GPU context now.
func (p *policy) allowed(site string) (bool, string) {
	if p.disabled != "" {
		return false, p.disabled
	}
	if r, ok := p.sites[site]; ok && site != "" {
		return false, r
	}
	if p.now().Before(p.blockAllUntil) {
		return false, "GPU blocked for all sites after repeated GPU hangs or resets"
	}
	return true, ""
}

// backoff returns how long to wait before the next helper start: 100 ms
// after the first recent loss, doubling per loss, counted from the last
// loss.
func (p *policy) backoff() time.Duration {
	t := p.now()
	p.losses = trimBefore(p.losses, t.Add(-lossWindow))
	n := len(p.losses)
	if n == 0 {
		return 0
	}
	d := backoffBase << (n - 1)
	if d > backoffMax {
		d = backoffMax
	}
	d -= t.Sub(p.losses[n-1])
	if d < 0 {
		d = 0
	}
	return d
}

// requiredExtensions are the GLES extensions the GPU path needs to expose
// the same WebGL profile as software (float and half-float color buffers,
// linear filtering of float textures, blending of float attachments). A
// driver without one of them is not used: software WebGL instead. This is
// a feature check, not a list of drivers (owner decision 2026-12-24: no
// driver blocklist; assume a recent GPU and driver).
var requiredExtensions = []string{
	"GL_EXT_color_buffer_float",
	"GL_EXT_color_buffer_half_float",
	"GL_OES_texture_float_linear",
	"GL_EXT_float_blend",
}

// missingFeature returns the first required extension r lacks ("" if
// none). The list comes from the helper and is only used to decide not to
// use it.
func missingFeature(r *proto.Ready) string {
	have := make(map[string]bool, len(r.Extensions))
	for _, e := range r.Extensions {
		have[e] = true
	}
	for _, e := range requiredExtensions {
		if !have[e] {
			return e
		}
	}
	return ""
}

// softwareRenderer reports software rasterisers (never accepted).
func softwareRenderer(r *proto.Ready) bool {
	s := strings.ToLower(r.GLRenderer + " " + r.GLVendor)
	for _, w := range []string{"llvmpipe", "softpipe", "swiftshader", "software rasterizer", "lavapipe"} {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}
