package dom

// Cooperative interruption of long host work.
//
// Script can ask for native work whose cost is linear (or worse) in the
// size of a hostile document: deep clones, range extraction, normalize,
// style resolution and layout of a million-node tree, rasterizing a path
// with millions of segments. The JS engine only checks its interrupt flag
// while bytecode runs, so such work used to ignore Stop and the script
// time limit. The work now polls Document.InterruptHook every few thousand
// steps through a Poller and stops early when it reports true.

// PollInterval is the number of Poller.Tick calls between two hook polls.
const PollInterval = 1024

// Interrupted reports whether host work for d should stop now (nil-safe).
func (d *Document) Interrupted() bool {
	return d != nil && (d.budget.Abandoned() || d.InterruptHook != nil && d.InterruptHook())
}

// Poller counts work steps and polls a document's interrupt hook every
// PollInterval steps. Once the hook reported true the Poller stays
// stopped. The zero Poller (no document) never stops.
type Poller struct {
	hook    func() bool
	b       *Budget // its Abandon stops the work too
	n       int
	stopped bool
}

// NewPoller returns a Poller for host work done on behalf of d (nil: none).
// Its first Tick polls, so that work nested in a loop (a deep clone per
// contained node) notices an interrupt seen by an outer poll at once.
func NewPoller(d *Document) Poller {
	if d == nil {
		return Poller{}
	}
	return Poller{hook: d.InterruptHook, b: d.budget, n: PollInterval - 1}
}

// PollerFunc returns a Poller that polls hook (nil: never stops).
func PollerFunc(hook func() bool) Poller { return Poller{hook: hook, n: PollInterval - 1} }

// Tick counts one step and reports whether the work should stop.
func (p *Poller) Tick() bool {
	if p.stopped {
		return true
	}
	if p.hook == nil && p.b == nil {
		return false
	}
	p.n++
	if p.n < PollInterval {
		return false
	}
	p.n = 0
	p.stopped = p.poll()
	return p.stopped
}

// TickN counts n steps at once (n >= 0).
func (p *Poller) TickN(n int) bool {
	if p.stopped {
		return true
	}
	if p.hook == nil && p.b == nil {
		return false
	}
	p.n += n
	if p.n < PollInterval {
		return false
	}
	p.n = 0
	p.stopped = p.poll()
	return p.stopped
}

// Stopped reports whether a previous Tick reported true.
func (p *Poller) Stopped() bool { return p.stopped }

func (p *Poller) poll() bool { return p.b.Abandoned() || p.hook != nil && p.hook() }
