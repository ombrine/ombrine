package js

// HostAttrHooks is an optional HostHooks extension: OwnAttrs gives the
// attributes of a property that GetOwn provides. Without it such a
// property is a writable, enumerable, configurable data property. WebIDL
// legacy platform objects need it: an indexed property without a setter
// is not writable, and the named properties of an interface with
// [LegacyUnenumerableNamedProperties] are not enumerable (Object.keys,
// for-in and JSON.stringify skip them). OwnAttrs is only called for a key
// GetOwn has just answered; it must not run script.
type HostAttrHooks interface {
	OwnAttrs(rt *Runtime, key PropertyKey) (writable, enumerable, configurable bool)
}

// hookAttrs returns the attributes of the hook-provided property k.
func (h *hostExotic) hookAttrs(rt *Runtime, k PropertyKey) (w, e, c bool) {
	if ah, ok := h.hooks.(HostAttrHooks); ok {
		return ah.OwnAttrs(rt, k)
	}
	return true, true, true
}
