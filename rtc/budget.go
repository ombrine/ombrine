package rtc

import "sync/atomic"

// Resource is one budgeted quantity.
type Resource int

// Budgeted resources. Levels (sockets, bytes, decoders...) are charged
// while held and released when freed; DecodePixelRate is the sum of the
// pixel rates the active decoders reserved.
const (
	ResPeerConnections Resource = iota
	ResSockets
	ResBufferedBytes
	ResDecoders
	ResDecodePixelRate // pixels per second
	ResEncoderTracks   // sending video tracks
	ResTURNAllocations
	ResDataChannels
	ResMDNSNames
	NumResources
)

var resourceNames = [NumResources]string{
	"peer-connections", "sockets", "buffered-bytes", "decoders",
	"decode-pixel-rate", "encoder-tracks", "turn-allocations",
	"data-channels", "mdns-names",
}

func (r Resource) String() string {
	if r >= 0 && r < NumResources {
		return resourceNames[r]
	}
	return "unknown"
}

// Caps are the per-resource caps of one Budget level; 0 means unlimited at
// that level (a parent may still cap it).
type Caps [NumResources]int64

// ProcessCaps are the process-wide caps of l.
func ProcessCaps(l Limits) Caps {
	l = l.WithDefaults()
	var c Caps
	c[ResPeerConnections] = int64(l.MaxPeerConnectionsPerProcess)
	c[ResSockets] = int64(l.MaxSocketsPerProcess)
	c[ResBufferedBytes] = l.MaxBufferedMediaPerProcess
	c[ResMDNSNames] = int64(l.MaxMDNSNamesPerProcess)
	return c
}

// PageCaps are the per-page caps of l.
func PageCaps(l Limits) Caps {
	l = l.WithDefaults()
	var c Caps
	c[ResPeerConnections] = int64(l.MaxPeerConnectionsPerPage)
	c[ResDecoders] = int64(l.MaxDecodersPerPage)
	c[ResDecodePixelRate] = l.MaxDecodePixelsPerSecond
	c[ResEncoderTracks] = int64(l.MaxSendingVideoTracksPerPage)
	return c
}

// PeerConnectionCaps are the per-peer-connection caps of l.
func PeerConnectionCaps(l Limits) Caps {
	l = l.WithDefaults()
	var c Caps
	c[ResSockets] = int64(l.MaxSocketsPerPC)
	c[ResBufferedBytes] = l.MaxBufferedMediaPerPC
	c[ResTURNAllocations] = int64(l.MaxTURNAllocations)
	c[ResDataChannels] = int64(l.MaxDataChannels)
	c[ResMDNSNames] = int64(l.MaxMDNSNamesPerPC)
	return c
}

// Budget is a level of resource accounting (process, page, peer
// connection) chained to its parent: a charge succeeds only if every level
// up to the root has room. All methods are goroutine-safe and lock-free.
// Over budget is a hard failure the caller reports (console error), never a
// crash.
type Budget struct {
	parent *Budget
	caps   Caps
	used   [NumResources]atomic.Int64
}

// NewBudget returns a budget level with caps under parent (nil for the
// root).
func NewBudget(parent *Budget, caps Caps) *Budget {
	return &Budget{parent: parent, caps: caps}
}

// Charge reserves n units of r at this level and every ancestor. It
// returns false, reserving nothing, when any level would exceed its cap.
// A nil Budget accepts everything. n <= 0 always succeeds.
func (b *Budget) Charge(r Resource, n int64) bool {
	if b == nil || n <= 0 || r < 0 || r >= NumResources {
		return true
	}
	limit := b.caps[r]
	for {
		cur := b.used[r].Load()
		next := cur + n
		if next < cur || (limit > 0 && next > limit) {
			return false
		}
		if b.used[r].CompareAndSwap(cur, next) {
			break
		}
	}
	if !b.parent.Charge(r, n) {
		b.used[r].Add(-n)
		return false
	}
	return true
}

// Release returns n units of r at this level and every ancestor. Releasing
// more than was charged clamps at zero and returns only what was held.
func (b *Budget) Release(r Resource, n int64) {
	if b == nil || n <= 0 || r < 0 || r >= NumResources {
		return
	}
	var released int64
	for {
		cur := b.used[r].Load()
		next := cur - n
		if next < 0 {
			next = 0
		}
		if b.used[r].CompareAndSwap(cur, next) {
			released = cur - next
			break
		}
	}
	// Only what this level really held is returned upstream, so an
	// over-release cannot free a sibling's charge.
	b.parent.Release(r, released)
}

// Used returns the units of r charged at this level.
func (b *Budget) Used(r Resource) int64 {
	if b == nil || r < 0 || r >= NumResources {
		return 0
	}
	return b.used[r].Load()
}

// Cap returns this level's cap for r (0 = unlimited here).
func (b *Budget) Cap(r Resource) int64 {
	if b == nil || r < 0 || r >= NumResources {
		return 0
	}
	return b.caps[r]
}

// Parent returns the enclosing level, nil at the root.
func (b *Budget) Parent() *Budget {
	if b == nil {
		return nil
	}
	return b.parent
}
