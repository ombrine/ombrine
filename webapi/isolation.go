package webapi

// Cross-origin isolation.
//
// The js runtime always defines SharedArrayBuffer, but browsers expose it
// only to cross-origin isolated documents (COOP: same-origin plus COEP:
// require-corp/credentialless), which this browser does not implement:
// `crossOriginIsolated` is always false. As in a non-isolated Chromium page,
// the SharedArrayBuffer global is removed, so feature checks such as
// `typeof SharedArrayBuffer !== 'undefined'` do not lead scripts into
// Atomics-based code paths (js has no Atomics yet; see js/TODO.md).
// No other webapi interface creates shared memory.
func (w *Window) installIsolation() {
	if v, err := w.global.Get(w.rt, "SharedArrayBuffer"); err == nil {
		w.sabCtor = v // kept for tests (isolation_export_test.go)
	}
	w.global.Delete(w.rt, "SharedArrayBuffer")
}
