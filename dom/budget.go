package dom

import (
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
	"weak"
)

// Aggregate DOM budget (security guidelines RES-01, RES-02).
//
// The HTML parser caps the nodes of one parse, but script can build a
// tree of any size (createElement in a loop, innerHTML of a huge string,
// cloneNode of a big subtree, detached trees kept in an array), and the
// DOM lives in Go memory that the JS heap accounting does not see. A
// Budget bounds the DOM of one page (every document of its frame tree,
// the documents its scripts create, template contents) and, through a
// process-wide total, of the whole browser.
//
// Accounting. Every node, attribute and character data byte is charged
// when it is created (newNode, attribute setters, data setters, clone)
// to the budget of the node document, as a weight: BudgetNodeCost per
// node (the node struct with its computed style and layout box) plus the
// string bytes. Nothing is credited when a node becomes garbage; instead
// the budget recounts what is really alive, like the JS heap accounting
// does: when the charges since the last recount reach half the weight it
// found then (at least a sixteenth of the page limit, so the walks cost
// amortized O(1) per charge), or a limit is crossed, it walks the trees
// that can still be
// reached: its documents, and the trees of the nodes script holds (webapi
// reports every node it wraps, NoteHeld; a detached tree kept by script
// always has a wrapped node in it, whose root the walk climbs to). Roots
// are weak pointers, so a dropped tree leaves the count once collected.
// A recount that still finds the page over a limit forces one garbage
// collection (rate-limited) and counts again before giving up.
//
// Failure. Over a limit the budget is exceeded until a recount finds it
// under again. Each charge while exceeded calls the exceed hooks: webapi
// terminates the running script (uncatchable, as for the JS heap limit),
// so createElement loops and innerHTML stop. The HTML parser stops (a
// document keeps the tree built so far; a fragment parse is abandoned
// before anything is inserted), and clones stop at a well-formed partial
// tree. Nothing panics. Charges themselves never fail, so the dom
// package's own invariants are untouched.
//
// Process total. procEst is the sum of the estimates (last recount plus
// charges since) of every open budget; the pacing above keeps each one
// within half its live weight (or a sixteenth of the page limit) of the
// truth. A charge that takes procEst past ProcessBudgetLimit exceeds the
// charging page's budget (the foreground page gets
// BudgetForegroundReserve more, so a background hog hits the ceiling
// first; the ui's memory governor then stops the heaviest background
// tab).
//
// Threading: a budget is charged and recounted on the goroutine that
// owns its page's DOM (the page's event loop). Usage, Exceeded and
// SetForeground are safe from any goroutine.

// Budget limits. Package variables so that tests and embedders can
// change them; a Budget reads them when it is created (SetLimits
// overrides them per budget).
var (
	// BudgetNodeCost is the weight of one node. A node with its computed
	// style, layout box and wrapper measured several KB of heap in the
	// hostile-page tests (garbage included); 1 KB is a conservative
	// floor that still admits a million-node page.
	BudgetNodeCost int64 = 1024
	// BudgetPageWeight bounds the weight of one page.
	BudgetPageWeight int64 = 3 << 29 // 1.5 GiB
	// BudgetPageNodes bounds the nodes of one page.
	BudgetPageNodes int64 = 2_000_000
	// BudgetForegroundReserve is the extra process headroom of the
	// foreground page.
	BudgetForegroundReserve int64 = 256 << 20
	// BudgetAttrCost is the weight of an attribute besides its strings.
	BudgetAttrCost int64 = 64
)

var (
	processBudgetLimit atomic.Int64 // 0: unlimited
	procEst            atomic.Int64 // sum of the estimates of open budgets
	lastBudgetGC       atomic.Int64 // unix nanos of the last forced collection
)

func init() { processBudgetLimit.Store(2 << 30) }

// SetProcessBudgetLimit sets the weight limit of all DOM budgets of the
// process together (0: none). The engine sets it from physical memory.
func SetProcessBudgetLimit(w int64) { processBudgetLimit.Store(w) }

// ProcessBudgetLimit returns the process-wide DOM weight limit.
func ProcessBudgetLimit() int64 { return processBudgetLimit.Load() }

// ProcessBudgetUsage returns the estimated weight of all open budgets.
func ProcessBudgetUsage() int64 { return procEst.Load() }

// budgetGCInterval rate-limits the collections forced by recounts.
const budgetGCInterval = 2 * time.Second

// Budget is the aggregate DOM budget of a page (see above).
type Budget struct {
	live       atomic.Int64 // weight found by the last recount
	liveNodes  atomic.Int64
	since      atomic.Int64 // weight charged since the last recount
	sinceNodes atomic.Int64
	over       atomic.Bool
	fg         atomic.Bool
	closed     atomic.Bool
	abandoned  atomic.Bool
	share      *atomic.Int64 // = live+since while open: b's part of procEst (released by Close or a cleanup)
	pace       atomic.Int64  // recount when since reaches it

	limW, limN int64

	mu        sync.Mutex
	roots     []weak.Pointer[Node]
	compactAt int
	hooks     map[int]func()
	nextHook  int

	// owner goroutine only
	lastCount time.Time
	counting  bool
	exceeded  int // times a charge found the budget exceeded (tests)
}

// NewBudget returns an empty budget with the package limits.
func NewBudget() *Budget {
	b := &Budget{limW: BudgetPageWeight, limN: BudgetPageNodes, share: new(atomic.Int64), compactAt: 1024}
	b.pace.Store(b.limW / 16)
	runtime.AddCleanup(b, func(s *atomic.Int64) { procEst.Add(-s.Swap(0)) }, b.share)
	return b
}

// SetLimits overrides the page limits of b (weight, nodes; <= 0 keeps).
func (b *Budget) SetLimits(weight, nodes int64) {
	if weight > 0 {
		b.limW = weight
	}
	if nodes > 0 {
		b.limN = nodes
	}
	b.pace.Store(max(b.live.Load()/2, b.limW/16))
}

// SetForeground marks b as the budget of the page the user looks at.
func (b *Budget) SetForeground(on bool) { b.fg.Store(on) }

// Usage returns the estimated weight and node count of b: the last
// recount plus what was charged since.
func (b *Budget) Usage() (weight, nodes int64) {
	if b == nil {
		return 0, 0
	}
	return b.live.Load() + b.since.Load(), b.liveNodes.Load() + b.sinceNodes.Load()
}

// Exceeded reports whether b is over a limit (until a recount finds it
// under again).
func (b *Budget) Exceeded() bool { return b != nil && b.over.Load() }

// AddExceedHook registers f, called on the owner goroutine by every
// charge made while b is exceeded. The result removes it.
func (b *Budget) AddExceedHook(f func()) (remove func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.hooks == nil {
		b.hooks = map[int]func(){}
	}
	id := b.nextHook
	b.nextHook++
	b.hooks[id] = f
	return func() {
		b.mu.Lock()
		delete(b.hooks, id)
		b.mu.Unlock()
	}
}

// Close takes b out of the process total (its page closed). Further
// charges still count against the page limits.
func (b *Budget) Close() {
	if b == nil || !b.closed.CompareAndSwap(false, true) {
		return
	}
	procEst.Add(-b.share.Swap(0))
	b.mu.Lock()
	b.roots = nil
	b.hooks = nil
	b.mu.Unlock()
}

// Recount walks what b can still reach and resets the estimate to it
// (owner goroutine). collect forces a garbage collection first.
func (b *Budget) Recount(collect bool) (weight, nodes int64) {
	if collect {
		lastBudgetGC.Store(time.Now().UnixNano())
		runtime.GC()
	}
	b.recount()
	return b.Usage()
}

// SetBudget makes b the budget of d's nodes. The nodes d already has are
// charged (a document parsed before it got its budget).
func (d *Document) SetBudget(b *Budget) {
	if d == nil || d.budget == b {
		return
	}
	d.budget = b
	if b == nil {
		return
	}
	b.addRoot(&d.Node)
	w, n := countTree(&d.Node, 1<<62, nil)
	b.charge(n, w-n*BudgetNodeCost)
}

// Budget returns d's DOM budget (nil: not accounted).
func (d *Document) Budget() *Budget {
	if d == nil {
		return nil
	}
	return d.budget
}

// BudgetExceeded reports whether d's budget is exceeded: the HTML parser
// and clones stop, script creating nodes is terminated. Host work polls
// it on the owner goroutine (the page's loop).
func (d *Document) BudgetExceeded() bool {
	if d == nil || d.budget == nil {
		return false
	}
	b := d.budget
	if b.abandoned.Load() {
		return true
	}
	return b.over.Load() && b.stillOver()
}

// BudgetAbandoned reports whether d's page is being replaced (Abandon):
// host work stops as interrupted, not as over the DOM size limit.
func (d *Document) BudgetAbandoned() bool {
	return d != nil && d.budget != nil && d.budget.abandoned.Load()
}

// stillOver re-evaluates the exceeded state when host work polls it
// (owner goroutine). The state is otherwise updated only by charges, and
// work refused before its first node charges nothing: an innerHTML parse
// refused at once would keep failing after the page (or the process
// total, when other pages shrank or closed) is back under its limits,
// and the script would get a catchable QuotaExceededError it retries
// forever. check recounts when due, clears a stale state, and while the
// page is still over runs the exceed hooks as a charge does, so the
// script that asked is terminated (as for the JS heap limit).
func (b *Budget) stillOver() bool {
	if b.counting {
		return b.overNow()
	}
	b.check()
	return b.over.Load()
}

// Abandon makes the host work of b's documents stop at its next poll
// (parsing, clones, style and layout through Poller and Interrupted),
// also outside script: the browser is replacing the page (it used too
// much memory) and a render step must not finish first. Restart undoes
// it, before the replacement document is built. Any goroutine.
func (b *Budget) Abandon() {
	if b != nil {
		b.abandoned.Store(true)
	}
}

// Restart forgets every tree b counted and clears the exceeded and
// abandoned states: the page's documents are being replaced (the
// out-of-memory error page), and the old ones must not keep the new one
// over the limit until they are collected. Owner goroutine.
func (b *Budget) Restart() {
	if b == nil {
		return
	}
	b.mu.Lock()
	clear(b.roots)
	b.roots = b.roots[:0]
	b.mu.Unlock()
	b.recount()
	b.over.Store(false)
	b.abandoned.Store(false)
}

// Abandoned reports whether Abandon is in effect (nil-safe).
func (b *Budget) Abandoned() bool { return b != nil && b.abandoned.Load() }

// NoteHeld tells n's budget that something outside the tree (a script
// wrapper) holds n, so a recount must count n's tree even when it is
// detached from every document.
func (n *Node) NoteHeld() {
	if n == nil || n.OwnerDocument == nil || n.OwnerDocument.budget == nil {
		return
	}
	n.OwnerDocument.budget.addRoot(n)
}

func (b *Budget) addRoot(n *Node) {
	if b.closed.Load() {
		return
	}
	b.mu.Lock()
	b.roots = append(b.roots, weak.Make(n))
	if len(b.roots) >= b.compactAt {
		b.compactLocked()
	}
	b.mu.Unlock()
}

// compactLocked drops the roots that were collected. (A held node with
// a parent stays: its ancestors may be removed later, and its tree is
// then reached only through it.)
func (b *Budget) compactLocked() {
	keep := b.roots[:0]
	for _, p := range b.roots {
		if n := p.Value(); n != nil {
			keep = append(keep, p)
		}
	}
	clear(b.roots[len(keep):])
	b.roots = keep
	b.compactAt = max(1024, 2*len(keep))
}

// charge adds nodes and weight (string bytes besides the node cost).
func (d *Document) charge(nodes, bytes int64) {
	if d == nil || d.budget == nil {
		return
	}
	d.budget.charge(nodes, bytes)
}

func (b *Budget) charge(nodes, bytes int64) {
	w := nodes*BudgetNodeCost + bytes
	if w <= 0 && nodes <= 0 {
		return
	}
	s := b.since.Add(w)
	sn := b.sinceNodes.Add(nodes)
	if !b.closed.Load() {
		b.share.Add(w)
		procEst.Add(w)
	}
	if s >= b.pace.Load() || b.over.Load() || b.live.Load()+s > b.limW || b.liveNodes.Load()+sn > b.limN || b.procOver() {
		b.check()
	}
}

// procOver reports whether the process total is over the limit (only
// open budgets are part of it).
func (b *Budget) procOver() bool {
	lim := processBudgetLimit.Load()
	if lim <= 0 || b.closed.Load() {
		return false
	}
	if b.fg.Load() {
		lim += BudgetForegroundReserve
	}
	return procEst.Load() > lim
}

func (b *Budget) overNow() bool {
	w, n := b.Usage()
	return w > b.limW || n > b.limN || b.procOver()
}

// check recounts when due and updates the exceeded state.
func (b *Budget) check() {
	if b.counting {
		return
	}
	now := time.Now()
	if b.since.Load() >= b.pace.Load() || b.since.Load() >= b.limW/8 || now.Sub(b.lastCount) >= time.Second {
		b.recount()
		if b.overNow() && now.UnixNano()-lastBudgetGC.Load() >= int64(budgetGCInterval) {
			// garbage that was not collected yet (dropped trees whose
			// weak roots are still set) may be what the walk found
			lastBudgetGC.Store(now.UnixNano())
			runtime.GC()
			b.recount()
		}
	}
	over := b.overNow()
	b.over.Store(over)
	if !over {
		return
	}
	b.exceeded++
	b.mu.Lock()
	hooks := make([]func(), 0, len(b.hooks))
	for _, f := range b.hooks {
		hooks = append(hooks, f)
	}
	b.mu.Unlock()
	for _, f := range hooks {
		f()
	}
}

// recount walks the trees of every live root once.
func (b *Budget) recount() {
	b.counting = true
	defer func() { b.counting = false }()
	b.mu.Lock()
	b.compactLocked()
	tops := make([]*Node, 0, len(b.roots))
	for _, p := range b.roots {
		if n := p.Value(); n != nil {
			tops = append(tops, n)
		}
	}
	b.mu.Unlock()
	seen := make(map[*Node]struct{}, len(tops))
	big := map[unsafe.Pointer]struct{}{}
	var w, n int64
	limit := 2 * b.limN // over anyway: stop walking
	for _, r := range tops {
		t := budgetTop(r)
		if _, ok := seen[t]; ok {
			continue
		}
		seen[t] = struct{}{}
		tw, tn := countTree(t, limit-n, big)
		w += tw
		n += tn
		if n >= limit {
			break
		}
	}
	b.live.Store(w)
	b.liveNodes.Store(n)
	b.since.Store(0)
	b.sinceNodes.Store(0)
	if !b.closed.Load() {
		procEst.Add(w - b.share.Swap(w))
	}
	b.pace.Store(max(w/2, b.limW/16))
	b.lastCount = time.Now()
}

// Discard tells b that the tree rooted at n is garbage (a fragment parse
// that was abandoned before its nodes were inserted): it no longer
// counts, without waiting for a collection, and the exceeded state is
// updated. Owner goroutine; n must not be reachable from script.
func (b *Budget) Discard(n *Node) {
	if b == nil || n == nil {
		return
	}
	b.mu.Lock()
	keep := b.roots[:0]
	for _, p := range b.roots {
		if v := p.Value(); v != nil && budgetTop(v) != n {
			keep = append(keep, p)
		}
	}
	clear(b.roots[len(keep):])
	b.roots = keep
	b.mu.Unlock()
	b.recount()
	b.over.Store(b.overNow())
}

// budgetTop returns the root of n's tree, climbing out of template
// contents and shadow trees to their host's tree.
func budgetTop(n *Node) *Node {
	for i := 0; i < 1<<22; i++ {
		switch {
		case n.Parent != nil:
			n = n.Parent
		case n.Host != nil:
			n = n.Host
		case n.ShadowHost() != nil:
			n = n.ShadowHost()
		default:
			return n
		}
	}
	return n
}

// bigString is the size above which a string shared by several nodes
// (clones share their data and attribute values) is counted once.
const bigString = 64 << 10

// countTree returns the weight and node count of root's tree, shadow
// trees and template contents included, stopping after maxNodes nodes.
// big (nil: no dedup) records the large strings already counted.
func countTree(root *Node, maxNodes int64, big map[unsafe.Pointer]struct{}) (w, n int64) {
	str := func(s string) int64 {
		if len(s) < bigString || big == nil {
			return int64(len(s))
		}
		p := unsafe.Pointer(unsafe.StringData(s))
		if _, ok := big[p]; ok {
			return 0
		}
		big[p] = struct{}{}
		return int64(len(s))
	}
	stack := []*Node{root}
	for len(stack) > 0 && n < maxNodes {
		sub := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for x := sub; x != nil && n < maxNodes; {
			n++
			w += BudgetNodeCost + str(x.Data) + int64(len(x.Target)+len(x.Name)+len(x.PublicID)+len(x.SystemID))
			for i := range x.Attrs {
				w += BudgetAttrCost + int64(len(x.Attrs[i].Name)) + str(x.Attrs[i].Value)
			}
			if x.TemplateContent != nil {
				stack = append(stack, x.TemplateContent)
			}
			if sr := x.ShadowRoot(); sr != nil {
				stack = append(stack, sr)
			}
			// pre-order successor within sub
			if x.FirstChild != nil {
				x = x.FirstChild
				continue
			}
			for x != sub && x.NextSibling == nil {
				x = x.Parent
			}
			if x == sub {
				break
			}
			x = x.NextSibling
		}
	}
	return w, n
}

// attrsWeight is the weight of an attribute list.
func attrsWeight(attrs []Attr) int64 {
	var w int64
	for i := range attrs {
		w += BudgetAttrCost + int64(len(attrs[i].Name)+len(attrs[i].Value))
	}
	return w
}
