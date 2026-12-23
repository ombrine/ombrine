//go:build windows

package windows

import "unsafe"

// x64: the double arguments of ElementProviderFromPoint (x in XMM1, y in
// XMM2) and IRangeValueProvider::SetValue (XMM1) are not seen by Go
// callbacks, which only spill the integer argument registers. A small
// thunk moves their bits into RDX/R8 and jumps to the Go callback, whose
// signature then takes them as uintptrs.

const uiaVariantPad = 8 // VARIANT is 24 bytes

// fromPoint thunk: movq rdx,xmm1; movq r8,xmm2; mov rax,imm64; jmp rax
func uiaFromPointThunkCode(target uintptr) []byte {
	b := []byte{0x66, 0x48, 0x0F, 0x7E, 0xCA, 0x66, 0x49, 0x0F, 0x7E, 0xD0, 0x48, 0xB8}
	b = appendU64(b, uint64(target))
	return append(b, 0xFF, 0xE0)
}

// setValue(double) thunk: movq rdx,xmm1; mov rax,imm64; jmp rax
func uiaSetDoubleThunkCode(target uintptr) []byte {
	b := []byte{0x66, 0x48, 0x0F, 0x7E, 0xCA, 0x48, 0xB8}
	b = appendU64(b, uint64(target))
	return append(b, 0xFF, 0xE0)
}

// Go-side signatures of the thunked callbacks.
func uiaFromPointCB(this, xbits, ybits, ppRet uintptr) uintptr {
	return uiaElementFromPoint(this, f64frombits(uint64(xbits)), f64frombits(uint64(ybits)), ppRet)
}

func uiaRangeSetCB(this, vbits uintptr) uintptr {
	return uiaRangeSetValue(this, f64frombits(uint64(vbits)))
}

// VARIANT arguments passed by value larger than 8 bytes go by reference.
func uiaRaisePropChanged(prov uintptr, prop int32, old, nw *uiaVariant) {
	procUiaRaiseAutomationPropertyChangedEvent.Call(prov, uintptr(prop),
		uintptr(unsafe.Pointer(old)), uintptr(unsafe.Pointer(nw)))
}
