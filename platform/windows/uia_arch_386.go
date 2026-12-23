//go:build windows

package windows

import "unsafe"

// 386 (stdcall): doubles are passed on the stack as two words, which Go
// callbacks read as two uintptr arguments: no thunk needed.

const uiaVariantPad = 0 // VARIANT is 16 bytes

func uiaFromPointThunkCode(target uintptr) []byte { return nil }
func uiaSetDoubleThunkCode(target uintptr) []byte { return nil }

func uiaFromPointCB(this, xlo, xhi, ylo, yhi, ppRet uintptr) uintptr {
	return uiaElementFromPoint(this, f64frombits(uint64(xlo)|uint64(xhi)<<32),
		f64frombits(uint64(ylo)|uint64(yhi)<<32), ppRet)
}

func uiaRangeSetCB(this, lo, hi uintptr) uintptr {
	return uiaRangeSetValue(this, f64frombits(uint64(lo)|uint64(hi)<<32))
}

// VARIANTs by value: four words each on the stack.
func uiaRaisePropChanged(prov uintptr, prop int32, old, nw *uiaVariant) {
	o := (*[4]uintptr)(unsafe.Pointer(old))
	n := (*[4]uintptr)(unsafe.Pointer(nw))
	procUiaRaiseAutomationPropertyChangedEvent.Call(prov, uintptr(prop), o[0], o[1], o[2], o[3], n[0], n[1], n[2], n[3])
}
