//go:build windows

package windows

import "unsafe"

// arm64: doubles arrive in D registers, which Go callbacks do not see. A
// thunk moves their bits into X registers (shifting the following
// pointer argument) and branches to the Go callback.

const uiaVariantPad = 8

func appendU32(b []byte, v uint32) []byte {
	return append(b, byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
}

// fromPoint(this X0, x D0, y D1, ppRet X1) -> (this, xbits, ybits, ppRet):
// mov x3,x1; fmov x1,d0; fmov x2,d1; ldr x16,lit; br x16; nop; lit
func uiaFromPointThunkCode(target uintptr) []byte {
	var b []byte
	for _, ins := range []uint32{0xAA0103E3, 0x9E660001, 0x9E660022, 0x58000070, 0xD61F0200, 0xD503201F} {
		b = appendU32(b, ins)
	}
	return appendU64(b, uint64(target))
}

// setValue(this X0, v D0) -> (this, vbits): fmov x1,d0; ldr x16,lit; br x16; nop; lit
func uiaSetDoubleThunkCode(target uintptr) []byte {
	var b []byte
	for _, ins := range []uint32{0x9E660001, 0x58000070, 0xD61F0200, 0xD503201F} {
		b = appendU32(b, ins)
	}
	return appendU64(b, uint64(target))
}

func uiaFromPointCB(this, xbits, ybits, ppRet uintptr) uintptr {
	return uiaElementFromPoint(this, f64frombits(uint64(xbits)), f64frombits(uint64(ybits)), ppRet)
}

func uiaRangeSetCB(this, vbits uintptr) uintptr {
	return uiaRangeSetValue(this, f64frombits(uint64(vbits)))
}

func uiaRaisePropChanged(prov uintptr, prop int32, old, nw *uiaVariant) {
	procUiaRaiseAutomationPropertyChangedEvent.Call(prov, uintptr(prop),
		uintptr(unsafe.Pointer(old)), uintptr(unsafe.Pointer(nw)))
}
