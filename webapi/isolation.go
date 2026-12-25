package webapi

import (
	"strconv"

	"browser/internal/sharedmem"
	"browser/js"
)

// Cross-origin isolation: SharedArrayBuffer, Atomics and shared memory.
//
// The js runtime always defines SharedArrayBuffer and Atomics. As in
// Chromium, the SharedArrayBuffer constructor is exposed only in
// cross-origin isolated contexts (window.crossOriginIsolated: COOP
// same-origin + COEP require-corp/credentialless, decided by the engine;
// dedicated workers inherit it), and only those may serialize a
// SharedArrayBuffer (postMessage to a dedicated worker of the same agent
// cluster). Atomics stays everywhere (Chromium keeps it; on a
// non-isolated page it only reaches non-shared buffers and the buffers of
// shared WebAssembly.Memory objects, which Chromium also allows).
//
// Without processes, isolation is a capability gate, not a process
// boundary (docs/security-model.md): every agent of every page shares
// this process, and the gate only decides which pages get shared memory
// and the 5 µs timers that come with it.
//
// Agents (js.Runtime.Agent): a window's event loop cannot block
// ([[CanBlock]] false: Atomics.wait and memory.atomic.wait throw), a
// worker's can. Interrupting the runtime (terminate(), the stop-script
// button) wakes a blocked wait. Atomics.waitAsync settles through the
// window's task queue.
func (w *Window) installIsolation() {
	if v, err := w.global.Get(w.rt, "SharedArrayBuffer"); err == nil {
		w.sabCtor = v // kept for tests (isolation_export_test.go)
	}
	if !w.sabTransferAllowed() {
		w.global.Delete(w.rt, "SharedArrayBuffer")
	}
	w.rt.SetCanBlock(w.wk != nil)
	w.rt.SetTaskPoster(func(fn func()) bool { return w.tryPost("atomics", fn) })
	w.RegisterCloneable(func(*js.Object) (any, bool) { return nil, false }, func(v any) js.Value {
		sc, ok := v.(*sabClone)
		if !ok {
			return js.Undefined
		}
		if r, err := w.deserializeSAB(sc); err == nil {
			return r.Value()
		}
		return js.Undefined
	})
}

// sabTransferAllowed reports whether this realm may create and serialize
// SharedArrayBuffers: its cross-origin isolated capability.
func (w *Window) sabTransferAllowed() bool {
	return w.CrossOriginIsolated()
}

// sabClone is the serialized form of a SharedArrayBuffer: the shared
// block itself (never copied), the sender's agent cluster (deserializing
// elsewhere fails: messageerror) and, for the fixed-length buffer of a
// growable block (a shared WebAssembly.Memory's buffer), its length.
type sabClone struct {
	b       *sharedmem.Buffer
	cluster string
	fixed   int // -1: the SharedArrayBuffer tracks the block (growable or fixed block)
}

func (*sabClone) notForStorage() {}

// serializeSAB implements the SharedArrayBuffer steps of
// StructuredSerializeInternal.
func (w *Window) serializeSAB(o *js.Object, b *sharedmem.Buffer, forStorage bool) (*sabClone, error) {
	if forStorage {
		return nil, dataCloneErr("SharedArrayBuffer")
	}
	if !w.sabTransferAllowed() {
		return nil, DOMErr("DataCloneError", "SharedArrayBuffer transfer requires self.crossOriginIsolated.")
	}
	sc := &sabClone{b: b, cluster: w.agentClusterKey(), fixed: -1}
	if b.Growable() {
		if g, err := o.Get(w.rt, "growable"); err == nil && !w.rt.ToBoolean(g) {
			bb, _ := o.ArrayBufferBytes()
			sc.fixed = len(bb)
		}
	}
	return sc, nil
}

// deserializeSAB recreates a SharedArrayBuffer over the same block in this
// realm; another agent cluster, a non-isolated realm, or a service worker
// gets a DataCloneError (messageerror).
func (w *Window) deserializeSAB(sc *sabClone) (*js.Object, error) {
	if sc == nil || sc.b == nil || !w.sabTransferAllowed() || (w.wk != nil && w.wk.sw != nil) || sc.cluster != w.agentClusterKey() {
		return nil, errDeserialize
	}
	if sc.fixed >= 0 {
		o := w.rt.NewFixedSharedArrayBuffer(sc.b, sc.fixed)
		return o, nil
	}
	return w.rt.NewSharedArrayBuffer(sc.b), nil
}

// agentClusterKey identifies the realm's agent cluster: scoped to the
// browsing context group (top-level page + its frames and dedicated
// workers), storage namespace, cross-origin-isolated bit, and origin
// (when cross-origin isolated) or site otherwise. Service workers always
// occupy their own isolated agent cluster.
func (w *Window) agentClusterKey() string {
	if w.wk != nil && w.wk.sw != nil {
		return "sw:" + strconv.FormatUint(w.clusterID, 10)
	}
	cid := w.clusterID
	if w.wk == nil {
		if top := w.topWindow(); top != nil && top.clusterID != 0 {
			cid = top.clusterID
		}
	}
	iso := "0"
	scope := siteKey(w.effOrigin())
	if w.CrossOriginIsolated() {
		iso = "1"
		scope = w.effOrigin().Key()
	}
	return w.opts.StorageNamespace + "\x00" + strconv.FormatUint(cid, 10) + "\x00" + iso + "\x00" + scope
}
