package webapi

// AudioWorklet: Worklet, AudioWorklet, AudioWorkletNode, AudioParamMap
// (main realm) and the AudioWorkletGlobalScope realm with
// registerProcessor, AudioWorkletProcessor, currentFrame, currentTime,
// sampleRate and port.
//
// Realm. Each BaseAudioContext gets its own AudioWorkletGlobalScope on
// the first addModule(): a *Window without a document, with its own
// js.Runtime (as a dedicated worker's: it reuses workerScope, workerHost
// and workerLoop, with no Worker object). Its JS runs on two goroutines,
// never at once: tasks (module evaluation, processor construction,
// message events) on the realm's own goroutine, and process() calls on
// the context's render goroutine (the audio thread), inside the render
// quantum with the engine's lock held. A one-slot semaphore (sem) is the
// realm lock. The renderer takes it at the first worklet node of a
// quantum and keeps it until the quantum ends, so that the realm's
// microtask checkpoint runs once after all processors of the quantum, as
// the spec's rendering loop does (a task or a message cannot run between
// two processors of one quantum).
//
// Hostile scripts. process() runs under a watchdog: a call that runs past
// its budget (workletCallBudget, 50 ms real-time, 2 s offline) is
// interrupted (js Runtime.Interrupt, uncatchable), its node outputs
// silence from that quantum on and processorerror fires, as when process()
// throws. A real-time processor that is merely too slow (its calls,
// steadily or in bursts, fell workletSlowBehind behind real time) is
// stopped the same way: it can never produce glitch-free audio and keeps
// the render goroutine, and the page's calls that need the engine lock,
// waiting. Promise jobs that never end (the quantum's microtask
// checkpoint overruns its budget) stop the whole realm. All processors
// of one quantum share workletQuantumBudget: past
// it the remaining worklet nodes of the quantum output silence (skipped,
// not stopped), so the engine lock is never held much longer than that.
// The renderer waits at most workletLockWait for the realm lock (a long
// message handler holds it; tasks run under the runtime's time limit,
// workletTaskLimit). The runtime has its own heap limit
// (workletMemoryLimit). Messages are bounded by the MessagePort limits
// (maxPortQueue per port, the page's message byte budget, the realm's
// task queue, maxWorkerTasks). A page may run workletMaxRealms realms.

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/internal/csp"
	"browser/internal/secfetch"
	"browser/js"
	"browser/media/webaudio"
	"browser/netload"
)

// Worklet budgets (variables so that tests can shrink them).
var (
	workletQuantumBudget   = 100 * time.Millisecond
	workletLockWait        = 3 * time.Millisecond
	workletLockWaitOffline = 2 * time.Second
)

// Budgets read by the render goroutine (atomics: tests change them).
var (
	workletCallBudget        atomic.Int64 // time.Duration; default 50 ms
	workletCallBudgetOffline atomic.Int64 // default 2 s
	workletSlowBehind        atomic.Int64 // how far behind real time a processor may fall; default 3 s
)

func init() {
	workletCallBudget.Store(int64(50 * time.Millisecond))
	workletCallBudgetOffline.Store(int64(2 * time.Second))
	workletSlowBehind.Store(int64(3 * time.Second))
}

const (
	workletTaskLimit   = 5 * time.Second
	workletMemoryLimit = 128 << 20
	workletMaxRealms   = 16
	workletFetchLimit  = 30 * time.Second
	f32Bytes           = 4 * webaudio.Quantum
)

// workletFetchSem bounds concurrent AudioWorklet.addModule fetch goroutines.
var workletFetchSem = make(chan struct{}, 32)

// hasActiveAudioWorklets reports whether w owns any live AudioWorklet realms
// (BFCache eligibility, bfcache.go).
func (w *Window) hasActiveAudioWorklets() bool {
	waMu.Lock()
	defer waMu.Unlock()
	st := webAudioStates[w]
	return st != nil && st.realms > 0
}

// ---------------------------------------------------------------- main side

// audioWorkletObj is a context's AudioWorklet object.
type audioWorkletObj struct {
	ch    *audioCtxHost
	obj   *js.Object
	port  *messagePort // AudioWorklet.port
	peer  *portCore    // AudioWorkletGlobalScope.port's core, adopted by the realm
	realm *workletRealm
}

// workletNodeState is the AudioWorkletNode part of an audioNodeHost.
type workletNodeState struct {
	port     *messagePort
	paramMap *js.Object
	proc     *wkProcessor
}

// audioParamMapHost is an AudioParamMap (readonly maplike).
type audioParamMapHost struct {
	names  []string
	params []*js.Object
}

// workletRealm is one AudioWorkletGlobalScope and its goroutine.
type workletRealm struct {
	parent *Window
	ctx    *webaudio.Context
	rate   float64
	h      *workerHandle // worker-style handle: terminated flag, loop, config
	loop   *workerLoop
	sem    chan struct{}
	peer   *portCore

	mu   sync.Mutex
	defs map[string][]webaudio.ParamDescriptor // registered processors (main thread reads)

	// Under sem:
	w          *Window
	ctors      map[string]js.Value
	pending    *pendingProcessor
	globalPort js.Value
	freeze     js.Value
	inQuantum  bool
	qframe     int64
	qstart     time.Time
	skipFrame  int64                     // a quantum whose remaining worklet nodes output silence
	busy       bool                      // the last wait for the realm lock timed out
	procs      map[*wkProcessor]struct{} // live processors
	released   atomic.Bool               // the realm's slot in webAudioState.realms was given back
	dog        workletWatchdog
}

// pendingProcessor is the processor construction data the
// AudioWorkletProcessor constructor consumes (once).
type pendingProcessor struct {
	port js.Value
	used bool
}

// awpHost is an AudioWorkletProcessor object's host.
type awpHost struct{ port js.Value }

// wkProcessor is the renderer of one AudioWorkletNode: the processor it
// constructs in the realm and the process() calls.
type wkProcessor struct {
	realm  *workletRealm
	node   *audioNodeHost // main thread only
	name   string
	opts   *sval
	core   *portCore // the processor's port (realm side), adopted at construction
	pnames []string

	// Under sem:
	state  int // wkNew, wkAlive, wkDead
	obj    *js.Object
	inArr  [][]*js.Object
	outArr [][]*js.Object
	inVal  js.Value
	outVal js.Value
	params *js.Object
	pk, pa []*js.Object // per param: length-1 and length-128 arrays
	pcur   []int
	debt   time.Duration // real-time: process() time beyond the quanta it rendered (workletSlowBehind)
}

const (
	wkNew = iota
	wkAlive
	wkDead
)

func (w *Window) installAudioWorklet() {
	if w.classes["BaseAudioContext"] == nil || w.wk != nil || !w.secureContext() {
		return
	}
	ctxOf := func(c *Call) *audioCtxHost { return HostAs[*audioCtxHost](c) }

	wl := w.DefineClass("Worklet", "", nil, 0)
	aw := w.DefineClass("AudioWorklet", "Worklet", nil, 0)
	wl.PromiseMethod("addModule", 1, func(c *Call) js.Value {
		a, ok := c.Host().(*audioWorkletObj)
		if !ok {
			c.TypeError("Illegal invocation")
		}
		c.Need(1)
		raw := w.ttValue(c, c.Arg(0), ttScriptURL, false, "Worklet addModule", "Failed to execute 'addModule' on 'Worklet': ")
		cred := secfetch.CredSameOrigin
		if o := c.Obj(1); o != nil {
			if v := c.Get(o, "credentials"); !v.IsUndefined() {
				switch w.toStr(v) {
				case "omit":
					cred = secfetch.CredOmit
				case "include":
					cred = secfetch.CredInclude
				case "same-origin":
				default:
					c.TypeError("Failed to execute 'addModule' on 'Worklet': The provided value is not a valid enum value of type RequestCredentials.")
				}
			}
		}
		u, err := w.resolveURLEnc(raw)
		if err != nil {
			return w.RejectedPromise(DOMErr("SyntaxError", "Failed to execute 'addModule' on 'Worklet': The URL '"+raw+"' is invalid."))
		}
		u = w.cspUpgrade(u)
		if !w.cspAllowsRequest(csp.ScriptSrcElem, u) { // the document's CSP (csp.go)
			return w.RejectedPromise(DOMErr("AbortError", "Unable to load a worklet's module."))
		}
		return w.waAddModule(a, u, cred)
	})
	aw.Getter("port", func(c *Call) js.Value {
		a, ok := c.Host().(*audioWorkletObj)
		if !ok {
			c.TypeError("Illegal invocation")
		}
		return a.port.JSObject().Value()
	})
	w.classes["BaseAudioContext"].Getter("audioWorklet", func(c *Call) js.Value {
		return w.waWorklet(ctxOf(c)).obj.Value()
	})

	// -- AudioParamMap --
	mkIt, _ := w.rt.Call(w.helper("pairIteratorProto"), js.Undefined, Str("AudioParamMap"))
	pm := w.DefineClass("AudioParamMap", "", nil, 0)
	pmOf := func(c *Call) *audioParamMapHost { return HostAs[*audioParamMapHost](c) }
	pm.Getter("size", func(c *Call) js.Value { return Int(len(pmOf(c).names)) })
	pm.Method("get", 1, func(c *Call) js.Value {
		m := pmOf(c)
		c.Need(1)
		k := c.Str(0)
		for i, n := range m.names {
			if n == k {
				return m.params[i].Value()
			}
		}
		return js.Undefined
	})
	pm.Method("has", 1, func(c *Call) js.Value {
		m := pmOf(c)
		c.Need(1)
		k := c.Str(0)
		for _, n := range m.names {
			if n == k {
				return Bool(true)
			}
		}
		return Bool(false)
	})
	pm.Method("forEach", 1, func(c *Call) js.Value {
		m := pmOf(c)
		fn := c.Arg(0)
		if !fn.IsCallable() {
			c.TypeError("Failed to execute 'forEach' on 'AudioParamMap': parameter 1 is not of type 'Function'.")
		}
		for i := range m.names {
			c.Call(fn, c.Arg(1), m.params[i].Value(), Str(m.names[i]), c.This)
		}
		return js.Undefined
	})
	pmIter := func(kind int) Fn {
		return func(c *Call) js.Value {
			m := pmOf(c)
			at := w.Func("", 1, func(c *Call) js.Value {
				i := int(c.Arg(0).Float())
				if i < 0 || i >= len(m.names) {
					return js.Undefined
				}
				return w.NewArray(Str(m.names[i]), m.params[i].Value())
			})
			return c.Call(mkIt, js.Undefined, at.Value(), Int(kind))
		}
	}
	pm.Method("entries", 0, pmIter(2))
	pm.Method("keys", 0, pmIter(0))
	pm.Method("values", 0, pmIter(1))
	pm.Iterable("entries")

	// -- AudioWorkletNode --
	wn := w.DefineClass("AudioWorkletNode", "AudioNode", func(c *Call) js.Value {
		w.waNewWorkletNode(c)
		return js.Undefined
	}, 2)
	wnOf := func(c *Call) *workletNodeState {
		h := HostAs[*audioNodeHost](c)
		if h.wk == nil {
			c.TypeError("Illegal invocation")
		}
		return h.wk
	}
	wn.Getter("parameters", func(c *Call) js.Value { return wnOf(c).paramMap.Value() })
	wn.Getter("port", func(c *Call) js.Value { return wnOf(c).port.JSObject().Value() })
	wn.Handlers("processorerror")
}

// waWorklet returns the context's AudioWorklet object (created on first
// use, with its port).
func (w *Window) waWorklet(ch *audioCtxHost) *audioWorkletObj {
	if ch.worklet != nil {
		return ch.worklet
	}
	a, b := &portCore{}, &portCore{}
	entangle(a, b)
	mp := w.newPortObject(a)
	a.setOwner(w, mp)
	wo := &audioWorkletObj{ch: ch, port: mp, peer: b}
	wo.obj = w.rt.NewHostObject(w.classes["AudioWorklet"].JS, wo)
	ch.worklet = wo
	return wo
}

// waAddModule implements AudioWorklet.addModule: the module is fetched in
// CORS mode with the strict MIME type check on a goroutine, then
// evaluated in the realm (created on first use).
func (w *Window) waAddModule(a *audioWorkletObj, u *url.URL, cred secfetch.Credentials) js.Value {
	p, resolve, reject := w.NewPromise()
	if a.realm == nil {
		st := w.webAudioSt()
		reserve := func() bool {
			waMu.Lock()
			defer waMu.Unlock()
			if st.realms >= workletMaxRealms {
				return false
			}
			st.realms++
			return true
		}
		full := !reserve() && !(w.evictFinishedWorklet() && reserve())
		if full {
			reject(w.ErrorValue(DOMErr("NotSupportedError", fmt.Sprintf("Failed to execute 'addModule' on 'Worklet': a page may run at most %d audio worklets.", workletMaxRealms))))
			return p.Value()
		}
		a.realm = w.newWorkletRealm(a)
	}
	r := a.realm
	abort := func(msg string) {
		w.Post("webaudio", func() { reject(w.ErrorValue(DOMErr("AbortError", msg))) })
	}
	// The fetch's settings, taken on the event loop.
	creator := w.effOrigin()
	var blob *blobURLEntry
	if strings.EqualFold(u.Scheme, "blob") {
		blob = lookupBlobURLFor(u.String(), w.blobClient()) // network_blob.go (FF-1)
	}
	req := secfetch.Request{URL: u, Dest: netload.DestScript, Mode: secfetch.CORS, Credentials: cred,
		Origin: creator, Initiator: w.docURL(), TopLevel: w.topDocURL(), InitiatorAddressSpace: w.addrSpace(),
		CrossSiteAncestor: w.crossSiteAncestor(), ReferrerPolicy: w.docReferrerPolicy(),
		NoReferrer: creator.IsOpaque()}
	cspList := w.CSPList()
	cspBase := csp.Request{Directive: csp.ScriptSrcElem}
	if !cspList.Empty() {
		cspSecfetch(&req, cspList, cspBase, w.cspPostReport)
	}
	ld := w.host.Loader()
	wctx := w.ctx
	allow := w.opts.ScriptURLAllowed // security.go
	select {
	case workletFetchSem <- struct{}{}:
	default:
		abort("Unable to load a worklet's module.")
		return p.Value()
	}
	go func() {
		defer func() { <-workletFetchSem }()
		src, final, err := fetchWorkletModule(wctx, ld, req, blob, creator.Key(), allow, cspList, cspBase)
		if err != nil {
			w.Post("console", func() {
				w.consoleOut("error", "Failed to load the audio worklet module "+redactForConsole(u)+": "+err.Error())
			})
			abort("Unable to load a worklet's module.")
			return
		}
		ok := r.loop.post(func() {
			ww := r.w
			if ww == nil || ww.halted() {
				abort("Unable to load a worklet's module.")
				return
			}
			ww.enter()
			_, err := ww.rt.RunModule(final.String(), src)
			if err != nil {
				ww.reportException(err)
			}
			ww.exit()
			if err != nil {
				abort("Unable to load a worklet's module.")
				return
			}
			w.Post("webaudio", func() { resolve(js.Undefined) })
		})
		if !ok {
			abort("Unable to load a worklet's module.")
		}
	}()
	return p.Value()
}

// fetchWorkletModule fetches a worklet module script (any goroutine).
func fetchWorkletModule(ctx context.Context, ld *netload.Loader, req secfetch.Request, blob *blobURLEntry, creatorKey string, allow func(*url.URL) bool, cspList *csp.List, cspBase csp.Request) (string, *url.URL, error) {
	u := req.URL
	if !scriptURLsAllowed(allow, u) {
		return "", nil, errScriptRefused
	}
	if strings.EqualFold(u.Scheme, "blob") {
		if blob == nil || blob.key != creatorKey {
			return "", nil, fmt.Errorf("blob URL not found")
		}
		if m, ok := netload.ParseMIMEType(blob.blob.typ); !ok || !secfetch.IsJavaScriptMIME(m.Essence()) {
			return "", nil, fmt.Errorf("the blob has a non-JavaScript MIME type %q", blob.blob.typ)
		}
		c := *u
		return decodeUTF8BOM(blob.blob.data), &c, nil
	}
	if ld == nil {
		return "", nil, fmt.Errorf("no loader")
	}
	fctx, cancel := context.WithTimeout(ctx, workletFetchLimit)
	defer cancel()
	resp, err := secfetch.Fetch(fctx, ld, req)
	if err != nil {
		return "", nil, err
	}
	if !scriptURLsAllowed(allow, resp.URLList...) || !scriptURLsAllowed(allow, resp.URL) {
		return "", nil, errScriptRefused
	}
	if !cspList.Empty() {
		if r := cspCheckHops(cspList, cspBase, resp.URLList); !r.Allowed {
			return "", nil, errCSPBlocked
		}
	}
	if !resp.OK() {
		return "", nil, fmt.Errorf("HTTP %d", resp.Status)
	}
	if !secfetch.ScriptMIMEOK(resp.Response) {
		return "", nil, fmt.Errorf("the server responded with a non-JavaScript MIME type of %q", resp.Header.Get("Content-Type"))
	}
	final := resp.URL
	if final == nil {
		final = u
	}
	return decodeUTF8BOM(resp.Body), final, nil
}

// waNewWorkletNode implements the AudioWorkletNode constructor.
func (w *Window) waNewWorkletNode(c *Call) {
	const errPre = "Failed to construct 'AudioWorkletNode': "
	c.Need(2)
	ch, ok := ArgHost[*audioCtxHost](c, 0)
	if !ok {
		c.TypeError(errPre + "parameter 1 is not of type 'BaseAudioContext'.")
	}
	name := c.Str(1)
	var r *workletRealm
	if ch.worklet != nil {
		r = ch.worklet.realm
	}
	var descs []webaudio.ParamDescriptor
	found := false
	if r != nil {
		r.mu.Lock()
		descs, found = r.defs[name]
		r.mu.Unlock()
	}
	if !found {
		c.DOMError("InvalidStateError", errPre+"AudioWorkletNode cannot be created: The node name '"+name+"' is not defined in AudioWorkletGlobalScope.")
	}
	if ch.ctx.State() == webaudio.StateClosed && !ch.offline {
		c.DOMError("InvalidStateError", errPre+"AudioWorkletNode cannot be created: No execution context available.")
	}

	// AudioWorkletNodeOptions (inherited AudioNodeOptions first, then own
	// members, each in lexicographic order).
	nIn, nOut := 1, 1
	var outCh []int
	var paramData map[string]float64
	optsVal := c.Arg(2)
	o := optsVal.Object()
	if o == nil && !optsVal.IsNullish() {
		c.TypeError(errPre + "The provided value is not of type 'AudioWorkletNodeOptions'.")
	}
	fwd := w.rt.NewObject() // the options as the processor constructor sees them
	if o != nil {
		for _, k := range []string{"channelCount", "channelCountMode", "channelInterpretation"} {
			if v := c.Get(o, k); !v.IsUndefined() {
				fwd.Set(w.rt, k, v)
			}
		}
		if v := c.Get(o, "numberOfInputs"); !v.IsUndefined() {
			nIn = int(toUint32(w.toNum(v)))
		}
		if v := c.Get(o, "numberOfOutputs"); !v.IsUndefined() {
			nOut = int(toUint32(w.toNum(v)))
		}
		if v := c.Get(o, "outputChannelCount"); !v.IsUndefined() {
			seq := c.Sequence(v)
			if len(seq) > webaudio.MaxWorkletPorts+1 {
				c.DOMError("IndexSizeError", errPre+"outputChannelCount is too long.")
			}
			outCh = make([]int, len(seq))
			for i, x := range seq {
				outCh[i] = int(toUint32(w.toNum(x)))
			}
		}
		if v := c.Get(o, "parameterData"); !v.IsUndefined() {
			po := v.Object()
			if po == nil {
				c.TypeError(errPre + "Failed to read the 'parameterData' property from 'AudioWorkletNodeOptions': The provided value is not of type 'record<DOMString, double>'.")
			}
			keys, err := po.Keys(w.rt)
			c.Check(err)
			paramData = map[string]float64{}
			pd := w.rt.NewObject()
			for i, k := range keys {
				if i >= webaudio.MaxWorkletParams*4 {
					break
				}
				f := w.toNum(c.Get(po, k))
				if math.IsNaN(f) || math.IsInf(f, 0) {
					c.TypeError(errPre + "The provided double value is non-finite.")
				}
				paramData[k] = f
				pd.Set(w.rt, k, Num(f))
			}
			fwd.Set(w.rt, "parameterData", pd.Value())
		}
		if v := c.Get(o, "processorOptions"); !v.IsUndefined() {
			if !v.IsObject() {
				c.TypeError(errPre + "Failed to read the 'processorOptions' property from 'AudioWorkletNodeOptions': The provided value is not of type 'object'.")
			}
			fwd.Set(w.rt, "processorOptions", v)
		}
	}
	if nIn == 0 && nOut == 0 {
		c.DOMError("NotSupportedError", errPre+"AudioWorkletNode cannot be created: number of inputs and number of outputs cannot be both zero.")
	}
	if nIn > webaudio.MaxWorkletPorts || nOut > webaudio.MaxWorkletPorts {
		c.DOMError("NotSupportedError", fmt.Sprintf("%sAudioWorkletNode cannot be created: number of inputs and outputs must be at most %d.", errPre, webaudio.MaxWorkletPorts))
	}
	if outCh != nil {
		for _, n := range outCh {
			if n < 1 || n > webaudio.MaxChannels {
				c.DOMError("NotSupportedError", fmt.Sprintf("%sAudioWorkletNode cannot be created: Output channel count (%d) is out of range [1, %d].", errPre, n, webaudio.MaxChannels))
			}
		}
		if len(outCh) != nOut {
			c.DOMError("IndexSizeError", errPre+"AudioWorkletNode cannot be created: Length of specified 'outputChannelCount' does not match the given number of outputs.")
		}
		arr := make([]js.Value, len(outCh))
		for i, n := range outCh {
			arr[i] = Int(n)
		}
		fwd.Set(w.rt, "outputChannelCount", w.NewArray(arr...))
	}
	fwd.Set(w.rt, "numberOfInputs", Int(nIn))
	fwd.Set(w.rt, "numberOfOutputs", Int(nOut))
	// Keys in IDL order for the processor (numberOfInputs and
	// numberOfOutputs always present, as in Chromium).
	ordered := w.rt.NewObject()
	for _, k := range []string{"channelCount", "channelCountMode", "channelInterpretation", "numberOfInputs", "numberOfOutputs", "outputChannelCount", "parameterData", "processorOptions"} {
		if ok, _ := fwd.Has(w.rt, k); ok {
			v, _ := fwd.Get(w.rt, k)
			ordered.Set(w.rt, k, v)
		}
	}
	sv, err := w.serialize(ordered.Value())
	c.Check(err)

	proc := &wkProcessor{realm: r, name: name, opts: sv}
	for _, d := range descs {
		proc.pnames = append(proc.pnames, d.Name)
	}
	n, err := ch.ctx.NewWorkletNode(webaudio.WorkletOptions{Inputs: nIn, Outputs: nOut, OutputChannels: outCh, Params: descs}, proc)
	if err != nil {
		c.Throw(waErr(err))
	}
	// (the node is processed from StartWorklet on, below: an exception
	// before leaves it inert)
	o2 := c.This.Object()
	h := &audioNodeHost{w: w, ch: ch, n: n, params: map[string]*js.Object{}, buffer: js.Undefined, media: js.Undefined, curve: js.Null}
	h.SetJSObject(o2)
	o2.SetHost(h)
	proc.node = h
	pmh := &audioParamMapHost{}
	for _, p := range n.Params() {
		po := w.rt.NewHostObject(w.classes["AudioParam"].JS, &audioParamHost{p: p, ch: ch})
		h.params[p.Name] = po
		pmh.names = append(pmh.names, p.Name)
		pmh.params = append(pmh.params, po)
	}
	a, b := &portCore{}, &portCore{}
	entangle(a, b)
	mp := w.newPortObject(a)
	a.setOwner(w, mp)
	proc.core = b
	h.wk = &workletNodeState{port: mp, proc: proc, paramMap: w.rt.NewHostObject(w.classes["AudioParamMap"].JS, pmh)}
	w.waApplyOptions(c, h, optsVal)
	for k, v := range paramData {
		paramData[k] = float64(float32(v))
	}
	// Construct the processor now in the realm (the renderer constructs it
	// itself if it gets there first).
	if !r.loop.post(func() { r.construct(proc) }) {
		b.close()
	}
	webaudio.StartWorklet(n, paramData)
}

// ---------------------------------------------------------------- realm

// newWorkletRealm starts the realm goroutine of a context's AudioWorklet.
func (w *Window) newWorkletRealm(a *audioWorkletObj) *workletRealm {
	ch := a.ch
	r := &workletRealm{parent: w, ctx: ch.ctx, rate: ch.ctx.SampleRate(), loop: newWorkerLoop(), sem: make(chan struct{}, 1),
		peer: a.peer, defs: map[string][]webaudio.ParamDescriptor{}, ctors: map[string]js.Value{}, skipFrame: -1}
	u := w.docURL()
	if u == nil {
		u = &url.URL{Scheme: "about", Opaque: "blank"}
	}
	cfg := workerConfig{url: u, origin: w.effOrigin(), creatorOrigin: w.effOrigin(), creatorURL: u, creatorSpace: w.addrSpace(),
		topURL: w.topDocURL(), partition: w.storagePartition(), crossSite: w.crossSiteAncestor(),
		secure: true, loader: w.host.Loader(), fonts: w.host.Fonts(), nb: w.netBudget(),
		creatorCSP: w.CSPList(), creatorRefPolicy: w.docReferrerPolicy(), clusterID: w.clusterID}
	topWin := w.topWindow()
	if w.wk != nil && w.wk.h != nil {
		topWin = w.wk.h.top
	}
	if topWin != nil && topWin.clusterID != 0 {
		cfg.clusterID = topWin.clusterID
	}
	cfg.opts = w.workerOptions()
	cfg.opts.TimeLimit = workletTaskLimit
	cfg.opts.MemoryLimit = workletMemoryLimit
	cfg.opts.MaxWorkers = -1
	r.h = &workerHandle{parent: w, top: topWin, outside: &portCore{}, inside: &portCore{}, group: &workerGroup{max: 1},
		loop: r.loop, cfg: cfg, done: make(chan struct{})}
	waMu.Lock()
	ch.realms = append(ch.realms, r)
	waMu.Unlock()
	go r.run()
	return r
}

// run is the realm goroutine.
func (r *workletRealm) run() {
	defer close(r.h.done)
	defer func() {
		if x := recover(); x != nil {
			r.parent.Post("console", func() {
				r.parent.consoleOut("error", fmt.Sprintf("internal error in audio worklet: %v", x))
			})
		}
		r.closeWindow()
	}()
	r.sem <- struct{}{}
	w := r.newWindow()
	r.h.mu.Lock()
	r.h.rt = w.rt
	r.h.mu.Unlock()
	r.w = w
	<-r.sem
	l := r.loop
	for !r.h.terminated.Load() {
		fn := l.pop()
		if fn == nil {
			select {
			case <-l.wake:
			case <-l.stop:
				return
			}
			continue
		}
		r.sem <- struct{}{}
		func() {
			defer func() {
				if x := recover(); x != nil {
					w.consoleOut("error", fmt.Sprintf("internal error in audio worklet task: %v", x))
				}
			}()
			fn()
		}()
		<-r.sem
	}
}

// closeWindow closes the realm's window once the renderer lets go of it.
func (r *workletRealm) closeWindow() {
	select {
	case r.sem <- struct{}{}:
	case <-time.After(5 * time.Second):
		return
	}
	defer func() { <-r.sem }()
	if r.w != nil {
		func() {
			defer func() { recover() }()
			r.w.Close()
		}()
	}
}

// terminate stops the realm (context closed, window closed). Any goroutine.
func (r *workletRealm) terminate() {
	if r == nil || !r.kill() {
		return
	}
	go func() {
		<-r.h.done
		r.release()
	}()
}

// kill stops the realm without taking any lock but the loop's: script
// is interrupted, no task runs any more, Process outputs silence. It
// reports whether this call stopped it. Any goroutine (the renderer too,
// with the engine lock held).
func (r *workletRealm) kill() bool {
	if r.h.terminated.Swap(true) {
		return false
	}
	r.h.mu.Lock()
	rt := r.h.rt
	r.h.mu.Unlock()
	if rt != nil {
		rt.Interrupt("audio worklet terminated")
	}
	r.loop.shutdown()
	return true
}

// release gives the realm's slot back to the page (once; waMu).
func (r *workletRealm) release() {
	if r.released.Swap(true) {
		return
	}
	waMu.Lock()
	if st := webAudioStates[r.parent]; st != nil && st.realms > 0 {
		st.realms--
	}
	waMu.Unlock()
}

// newWindow creates the AudioWorkletGlobalScope (realm goroutine, sem held).
func (r *workletRealm) newWindow() *Window {
	cfg := &r.h.cfg
	u := *cfg.url
	wk := &workerScope{h: r.h, url: &u, topURL: cfg.topURL, siteCookies: crossSiteForCookies(), crossSite: cfg.crossSite,
		partition: cfg.partition, module: true, secure: true, loop: r.loop, creatorSpace: cfg.creatorSpace}
	host := &workerHost{wk: wk, loader: cfg.loader, fonts: cfg.fonts, parent: r.parent}
	w := newWindowCore(host, cfg.opts)
	w.wk, wk.w = wk, w
	w.nb = cfg.nb
	if cfg.clusterID != 0 {
		w.clusterID = cfg.clusterID
	}
	w.SetEffectiveOrigin(cfg.origin)
	w.setWorkerCSP(cfg.creatorCSP)
	w.setWorkerRefPolicy(cfg.creatorRefPolicy, nil)
	w.installAudioWorkletScope(r)
	w.installCompileHooks()
	return w
}

// installAudioWorkletScope defines the AudioWorkletGlobalScope's globals.
func (w *Window) installAudioWorkletScope(r *workletRealm) {
	w.installCore()
	wgs := w.DefineClass("WorkletGlobalScope", "", nil, 0)
	ags := w.DefineClass("AudioWorkletGlobalScope", "WorkletGlobalScope", nil, 0)
	w.global.SetPrototype(ags.Proto())
	ags.global = w.global
	w.eventTargetProto = w.classes["EventTarget"].Proto()
	w.classes["Window"] = wgs

	frame := func() int64 {
		if r.inQuantum {
			return r.qframe
		}
		return r.ctx.CurrentFrame()
	}
	ags.Getter("currentFrame", func(c *Call) js.Value { return Num(float64(frame())) })
	ags.Getter("currentTime", func(c *Call) js.Value { return Num(float64(frame()) / r.rate) })
	ags.Getter("sampleRate", func(c *Call) js.Value { return Num(r.rate) })
	ags.Getter("port", func(c *Call) js.Value { return r.globalPort })
	ags.Method("registerProcessor", 2, func(c *Call) js.Value {
		r.registerProcessor(c)
		return js.Undefined
	})

	w.installConsole()
	w.installIsolation()
	// Worklet agents cannot block (HTML / Web Audio spec): override
	// installIsolation's w.wk != nil worker default.
	w.rt.SetCanBlock(false)
	w.installMessaging() // MessagePort, MessageChannel (no Worker: MaxWorkers < 0)
	w.global.Delete(w.rt, "BroadcastChannel")
	w.safeInstall("encoding", func() {
		w.net = &netState{}
		w.initNetHelpers()
		w.installURL()
		w.installEncoding()
	})
	// WebAssembly, as in Chromium's AudioWorkletGlobalScope (a V8
	// builtin there); compileStreaming/instantiateStreaming are
	// [Exposed=(Window,Worker)] and need Response, which worklets lack.
	// Wasm code run by process() polls the runtime's interrupt, so the
	// watchdog stops it like JS.
	w.safeInstall("WebAssembly", func() {
		w.installWasm()
		if ns, _ := w.global.Get(w.rt, "WebAssembly"); ns.IsObject() {
			ns.Object().Delete(w.rt, "compileStreaming")
			ns.Object().Delete(w.rt, "instantiateStreaming")
		}
	})

	awp := w.DefineClass("AudioWorkletProcessor", "", func(c *Call) js.Value {
		pp := r.pending
		if pp == nil || pp.used {
			c.TypeError("Failed to construct 'AudioWorkletProcessor': Illegal constructor")
		}
		pp.used = true
		if o := c.This.Object(); o != nil {
			o.SetHost(&awpHost{port: pp.port})
		}
		return js.Undefined
	}, 0)
	awp.Getter("port", func(c *Call) js.Value { return HostAs[*awpHost](c).port })

	for _, k := range workerOnlyHidden {
		w.global.Delete(w.rt, k)
	}
	w.addIndexedIterators()
	w.installProtoGuards()
	r.freeze = w.helper("freeze")
	if r.peer != nil {
		r.globalPort = w.adoptPort(r.peer)
	} else {
		r.globalPort = js.Null
	}
}

// registerProcessor implements AudioWorkletGlobalScope.registerProcessor.
func (r *workletRealm) registerProcessor(c *Call) {
	const errPre = "Failed to execute 'registerProcessor' on 'AudioWorkletGlobalScope': "
	w := c.W
	c.Need(2)
	name := c.Str(0)
	if name == "" {
		c.DOMError("NotSupportedError", errPre+"The processor name cannot be empty.")
	}
	if _, ok := r.ctors[name]; ok {
		c.DOMError("NotSupportedError", errPre+"A class with name:'"+name+"' is already registered.")
	}
	if len(r.ctors) >= 4096 {
		c.DOMError("NotSupportedError", errPre+"too many processors registered.")
	}
	ctor := c.Arg(1).Object()
	if ctor == nil || !ctor.IsConstructor() {
		c.TypeError(errPre + "The provided callback is not a constructor.")
	}
	if !c.Get(ctor, "prototype").IsObject() {
		c.TypeError(errPre + "The 'prototype' object on the class does not exist.")
	}
	var descs []webaudio.ParamDescriptor
	if dv := c.Get(ctor, "parameterDescriptors"); !dv.IsUndefined() {
		seq := c.Sequence(dv)
		if len(seq) > webaudio.MaxWorkletParams {
			c.DOMError("NotSupportedError", errPre+"too many parameter descriptors.")
		}
		seen := map[string]bool{}
		for _, item := range seq {
			io := item.Object()
			if io == nil {
				c.TypeError(errPre + "The provided value is not of type 'AudioParamDescriptor'.")
			}
			d := webaudio.ParamDescriptor{Min: -math.MaxFloat32, Max: math.MaxFloat32}
			if v := c.Get(io, "automationRate"); !v.IsUndefined() {
				switch w.toStr(v) {
				case "a-rate":
				case "k-rate":
					d.Rate = webaudio.KRate
				default:
					c.TypeError(errPre + "The provided value is not a valid enum value of type AutomationRate.")
				}
			}
			flt := func(k string, def float64) float64 {
				v := c.Get(io, k)
				if v.IsUndefined() {
					return def
				}
				f := w.toNum(v)
				if math.IsNaN(f) || math.IsInf(f, 0) {
					c.TypeError(errPre + "The provided float value is non-finite.")
				}
				return float64(float32(f))
			}
			d.Default = flt("defaultValue", 0)
			d.Max = flt("maxValue", math.MaxFloat32)
			d.Min = flt("minValue", -math.MaxFloat32)
			nv := c.Get(io, "name")
			if nv.IsUndefined() {
				c.TypeError(errPre + "Failed to read the 'name' property from 'AudioParamDescriptor': Required member is undefined.")
			}
			d.Name = w.toStr(nv)
			if seen[d.Name] {
				c.DOMError("NotSupportedError", errPre+"Duplicated name '"+d.Name+"' in parameterDescriptors.")
			}
			seen[d.Name] = true
			if d.Default < d.Min || d.Default > d.Max {
				c.DOMError("InvalidStateError", errPre+"The default value of AudioParam '"+d.Name+"' is out of range.")
			}
			descs = append(descs, d)
		}
	}
	r.ctors[name] = c.Arg(1)
	r.mu.Lock()
	r.defs[name] = descs
	r.mu.Unlock()
}

// construct creates p's processor in the realm (sem held; a loop task or
// the renderer).
func (r *workletRealm) construct(p *wkProcessor) {
	if p.state != wkNew {
		return
	}
	p.state = wkDead
	w := r.w
	if w == nil || w.halted() {
		return
	}
	ctor, ok := r.ctors[p.name]
	if !ok {
		return
	}
	port := w.adoptPort(p.core)
	m := &message{data: p.opts}
	p.opts = nil // Go memory outside the JS heap: not kept past construction
	opts, _, err := w.deserializeMessage(m)
	if err != nil {
		r.processorError(p, err)
		return
	}
	r.pending = &pendingProcessor{port: port}
	w.enter()
	v, err := w.rt.Construct(ctor, opts)
	w.exit()
	r.pending = nil
	if err != nil {
		r.processorError(p, err)
		return
	}
	o := v.Object()
	if _, ok := o.Host().(*awpHost); o == nil || !ok {
		r.processorError(p, w.rt.NewError(js.TypeError, "The constructor of the AudioWorkletProcessor did not return an AudioWorkletProcessor."))
		return
	}
	p.obj = o
	p.state = wkAlive
	if r.procs == nil {
		r.procs = map[*wkProcessor]struct{}{}
	}
	r.procs[p] = struct{}{}
}

// processorError marks p dead and fires processorerror at its node (sem
// held).
func (r *workletRealm) processorError(p *wkProcessor, err error) {
	p.state = wkDead
	delete(r.procs, p)
	w := r.w
	var msg, file string
	var line, col int
	if ie, ok := err.(*js.InterruptedError); ok {
		msg = fmt.Sprintf("AudioWorkletProcessor '%s' was stopped: %v", p.name, ie.Reason)
		w.consoleOut("error", msg)
	} else {
		msg, file, line, col, _ = w.errorInfo(err)
		w.consoleOut("error", msg)
	}
	node := p.node
	parent := r.parent
	parent.Post("webaudio", func() {
		if node == nil {
			return
		}
		ed := &EventData{Message: msg, Filename: file, Lineno: line, Colno: col, Values: map[string]js.Value{"error": js.Null}}
		parent.FireEventData(node, "processorerror", "ErrorEvent", false, false, ed)
	})
}

// ---------------------------------------------------------------- rendering

// enterQuantum takes the realm lock for the quantum at io.Frame (render
// goroutine, engine lock held). false: the realm is busy or the quantum's
// worklet budget is spent; the node outputs silence this quantum.
func (r *workletRealm) enterQuantum(io *webaudio.WorkletIO) bool {
	if r.inQuantum {
		if r.qframe != io.Frame {
			// a quantum that ended without its hook (cannot happen); recover
			r.endQuantum()
		} else {
			return time.Since(r.qstart) < workletQuantumBudget
		}
	}
	if r.skipFrame == io.Frame {
		return false
	}
	select {
	case r.sem <- struct{}{}:
	default:
		// Offline rendering waits for a task in progress, briefly once a
		// wait timed out (a script that keeps the realm busy must not
		// keep the engine lock for workletLockWaitOffline every quantum).
		wait := workletLockWait
		if r.ctx.Offline() && !r.busy {
			wait = workletLockWaitOffline
		}
		t := time.NewTimer(wait)
		select {
		case r.sem <- struct{}{}:
			t.Stop()
		case <-t.C:
			r.skipFrame = io.Frame
			r.busy = true
			return false
		}
	}
	if r.w == nil || r.w.halted() {
		<-r.sem
		r.skipFrame = io.Frame
		return false
	}
	r.busy = false
	r.inQuantum = true
	r.qframe = io.Frame
	r.qstart = time.Now()
	r.w.enter()
	io.AtQuantumEnd(r, r.endQuantum)
	return true
}

// endQuantum runs the realm's microtask checkpoint and lets go of the
// realm lock (end of the quantum, render goroutine).
func (r *workletRealm) endQuantum() {
	if !r.inQuantum {
		return
	}
	w := r.w
	if r.h.terminated.Load() {
		w.rt.Interrupt("audio worklet terminated") // no microtasks of a closing realm
	}
	r.dog.arm(w.rt, r.callBudget())
	func() {
		defer func() {
			if x := recover(); x != nil {
				w.consoleOut("error", fmt.Sprintf("internal error in audio worklet checkpoint: %v", x))
			}
		}()
		w.exit()
	}()
	if r.dog.disarm(w.rt, r.h.terminated.Load()) && !r.h.terminated.Load() {
		// Promise jobs that never end (each quantum's process() can queue
		// them again): no processor can be blamed, so the realm stops and
		// every live processor reports the error.
		msg := fmt.Sprintf("the AudioWorkletGlobalScope's microtasks ran longer than the %v render budget", r.callBudget())
		w.consoleOut("error", msg)
		r.kill()
		for p := range r.procs {
			r.processorError(p, &js.InterruptedError{Reason: msg})
		}
		go r.release()
	}
	r.inQuantum = false
	<-r.sem
}

func (r *workletRealm) callBudget() time.Duration {
	if r.ctx.Offline() {
		return time.Duration(workletCallBudgetOffline.Load())
	}
	return time.Duration(workletCallBudget.Load())
}

// Process implements webaudio.WorkletRenderer (render goroutine, engine
// lock held).
func (p *wkProcessor) Process(io *webaudio.WorkletIO) (keep, ok bool) {
	r := p.realm
	if r == nil || r.h.terminated.Load() {
		return false, false
	}
	if !r.enterQuantum(io) {
		return true, true
	}
	w := r.w
	if p.state == wkNew {
		r.dog.arm(w.rt, r.callBudget())
		r.construct(p)
		if r.dog.disarm(w.rt, r.h.terminated.Load()) && p.state != wkDead {
			p.state = wkDead
		}
	}
	if p.state != wkAlive {
		return false, false
	}
	start := time.Now()
	r.dog.arm(w.rt, r.callBudget())
	keep, err := p.call(w, io)
	fired := r.dog.disarm(w.rt, r.h.terminated.Load())
	if r.h.terminated.Load() {
		return false, false // closing: no processorerror
	}
	if fired && err == nil {
		err = &js.InterruptedError{Reason: fmt.Sprintf("process() ran longer than its %v budget", r.callBudget())}
	}
	if ie, ok := err.(*js.InterruptedError); ok && fired {
		ie.Reason = fmt.Sprintf("process() ran longer than its %v budget", r.callBudget())
	}
	if err == nil && !r.ctx.Offline() {
		// Wall-clock debt: each call adds its time minus the quantum's
		// duration (never below 0), so a processor that is slower than
		// real time on average, steadily or in bursts, is stopped once it
		// has fallen workletSlowBehind behind.
		p.debt += time.Since(start) - time.Duration(float64(webaudio.Quantum)/r.rate*float64(time.Second))
		p.debt = max(p.debt, 0)
		if lim := time.Duration(workletSlowBehind.Load()); p.debt > lim {
			err = &js.InterruptedError{Reason: fmt.Sprintf("process() fell %v behind real time", lim)}
		}
	}
	if err != nil {
		for _, out := range io.Outputs {
			for _, ch := range out {
				clear(ch)
			}
		}
		r.processorError(p, err)
		return false, false
	}
	return keep, true
}

// call runs one process() call (sem held, watchdog armed).
func (p *wkProcessor) call(w *Window, io *webaudio.WorkletIO) (bool, error) {
	rt := w.rt
	fn, err := p.obj.Get(rt, "process")
	if err != nil {
		return false, err
	}
	if !fn.IsCallable() {
		return false, rt.NewError(js.TypeError, "Failed to execute 'process' on 'AudioWorkletProcessor': The provided callback is not callable.")
	}
	if p.inVal, err = p.portValue(w, io.Inputs, &p.inArr, p.inVal); err != nil {
		return false, err
	}
	if p.outVal, err = p.portValue(w, io.Outputs, &p.outArr, p.outVal); err != nil {
		return false, err
	}
	for i, chans := range io.Inputs {
		for c, src := range chans {
			if b, _, ok := p.inArr[i][c].TypedArrayBytes(); ok && len(b) >= f32Bytes {
				for k, v := range src[:webaudio.Quantum] {
					binary.LittleEndian.PutUint32(b[4*k:], math.Float32bits(v))
				}
			}
		}
	}
	for o := range io.Outputs {
		for _, a := range p.outArr[o] {
			if b, _, ok := a.TypedArrayBytes(); ok {
				clear(b)
			}
		}
	}
	if err := p.paramValue(w, io.Params); err != nil {
		return false, err
	}
	v, err := rt.Call(fn, p.obj.Value(), p.inVal, p.outVal, p.params.Value())
	if err != nil {
		return false, err
	}
	for o, chans := range io.Outputs {
		for c, dst := range chans {
			b, _, ok := p.outArr[o][c].TypedArrayBytes()
			if !ok || len(b) < f32Bytes {
				continue // transferred away: silence
			}
			for k := range dst[:webaudio.Quantum] {
				dst[k] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*k:]))
			}
		}
	}
	return rt.ToBoolean(v), nil
}

// portValue returns the frozen array of frozen arrays of Float32Arrays
// for inputs or outputs, reusing the previous one while the channel
// layout is unchanged and no buffer was transferred away.
func (p *wkProcessor) portValue(w *Window, layout [][][]float32, cache *[][]*js.Object, prev js.Value) (js.Value, error) {
	same := prev.IsObject() && len(*cache) == len(layout)
	for i := 0; same && i < len(layout); i++ {
		if len((*cache)[i]) != len(layout[i]) {
			same = false
			break
		}
		for _, a := range (*cache)[i] {
			if b, _, ok := a.TypedArrayBytes(); !ok || len(b) != f32Bytes {
				same = false
				break
			}
		}
	}
	if same {
		return prev, nil
	}
	rt := w.rt
	arrs := make([][]*js.Object, len(layout))
	outer := make([]js.Value, len(layout))
	for i, chans := range layout {
		vals := make([]js.Value, len(chans))
		arrs[i] = make([]*js.Object, len(chans))
		for c := range chans {
			a := rt.NewTypedArray(js.TypedFloat32, make([]byte, f32Bytes))
			arrs[i][c] = a
			vals[c] = a.Value()
		}
		inner := w.NewArray(vals...)
		if _, err := inner.Object().SetIntegrity(rt, true); err != nil {
			return js.Undefined, err
		}
		outer[i] = inner
	}
	ov := w.NewArray(outer...)
	if _, err := ov.Object().SetIntegrity(rt, true); err != nil {
		return js.Undefined, err
	}
	*cache = arrs
	return ov, nil
}

// paramValue fills the parameters object: name -> Float32Array of 128
// values, or of one value when constant over the quantum.
func (p *wkProcessor) paramValue(w *Window, vals [][]float32) error {
	rt := w.rt
	if p.params == nil {
		p.params = rt.NewObject()
		p.pk = make([]*js.Object, len(p.pnames))
		p.pa = make([]*js.Object, len(p.pnames))
		p.pcur = make([]int, len(p.pnames))
	}
	for k, name := range p.pnames {
		if k >= len(vals) {
			break
		}
		v := vals[k]
		want, arr := 1, &p.pk[k]
		size := 4
		if len(v) > 1 {
			want, arr, size = 2, &p.pa[k], f32Bytes
		}
		if *arr != nil {
			if b, _, ok := (*arr).TypedArrayBytes(); !ok || len(b) != size {
				*arr = nil
			}
		}
		if *arr == nil {
			*arr = rt.NewTypedArray(js.TypedFloat32, make([]byte, size))
			p.pcur[k] = 0
		}
		if p.pcur[k] != want {
			p.params.DefineDataProperty(name, (*arr).Value(), true, true, true)
			p.pcur[k] = want
		}
		if b, _, ok := (*arr).TypedArrayBytes(); ok {
			for i, x := range v {
				binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(x))
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------- watchdog

// workletWatchdog interrupts a realm's runtime when one call overruns.
// Only one call of a realm runs at a time (sem).
type workletWatchdog struct {
	mu      sync.Mutex
	seq     uint64
	running bool
	fired   bool
	t       *time.Timer
}

func (d *workletWatchdog) arm(rt *js.Runtime, budget time.Duration) {
	d.mu.Lock()
	d.seq++
	s := d.seq
	d.running, d.fired = true, false
	d.t = time.AfterFunc(budget, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.running && d.seq == s {
			d.fired = true
			rt.Interrupt("audio worklet time budget exceeded")
		}
	})
	d.mu.Unlock()
}

// disarm reports whether the call overran. Its interrupt is cleared
// unless keep (the realm is being terminated: the termination
// interrupt must stay).
func (d *workletWatchdog) disarm(rt *js.Runtime, keep bool) bool {
	d.mu.Lock()
	d.running = false
	if d.t != nil {
		d.t.Stop()
		d.t = nil
	}
	f := d.fired
	d.fired = false
	d.mu.Unlock()
	if f && !keep {
		rt.ClearInterrupt()
	}
	return f
}

// closeWorklets terminates the context's AudioWorklet realm.
// (Any goroutine: the window's cleanup goroutine calls it too.)
func (h *audioCtxHost) closeWorklets() {
	waMu.Lock()
	rs := append([]*workletRealm(nil), h.realms...)
	waMu.Unlock()
	for _, r := range rs {
		r.terminate()
	}
}

// evictFinishedWorklet makes room for a new realm when the page is at
// workletMaxRealms: the realm of an OfflineAudioContext that finished
// rendering is stopped (its port can no longer talk to it; Chromium tears
// such a worklet down with the context). Reports whether a slot was
// freed. Main thread; waMu not held.
func (w *Window) evictFinishedWorklet() bool {
	waMu.Lock()
	var cands []*audioCtxHost
	if st := webAudioStates[w]; st != nil {
		for h := range st.contexts {
			if h.offline && len(h.realms) > 0 {
				cands = append(cands, h)
			}
		}
	}
	waMu.Unlock()
	for _, h := range cands {
		if h.ctx.State() != webaudio.StateClosed {
			continue
		}
		waMu.Lock()
		rs := h.realms
		h.realms = nil
		waMu.Unlock()
		for _, r := range rs {
			r.terminate()
			r.release()
		}
		if len(rs) > 0 {
			return true
		}
	}
	return false
}
