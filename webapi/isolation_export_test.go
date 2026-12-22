package webapi

// ExposeSharedArrayBufferForTest puts the SharedArrayBuffer constructor
// that installIsolation hides back on the global object, so tests can
// still check how bindings treat shared buffers.
func (w *Window) ExposeSharedArrayBufferForTest() {
	if w.sabCtor.IsObject() {
		w.global.DefineDataProperty("SharedArrayBuffer", w.sabCtor, true, false, true)
	}
}
