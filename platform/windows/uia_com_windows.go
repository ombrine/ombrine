//go:build windows

package windows

// COM plumbing of the UI Automation provider: provider objects living in
// process-heap memory (so the UIA core can keep raw pointers to them),
// vtables of syscall callbacks, IUnknown, and the Win32/OLE helpers
// (VARIANT, BSTR, SAFEARRAY). The provider logic is in uia_windows.go.

import (
	"math"
	"sync"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"browser/a11y"
)

var (
	uiacore  = syscall.NewLazyDLL("uiautomationcore.dll")
	oleaut32 = syscall.NewLazyDLL("oleaut32.dll")

	procUiaReturnRawElementProvider            = uiacore.NewProc("UiaReturnRawElementProvider")
	procUiaHostProviderFromHwnd                = uiacore.NewProc("UiaHostProviderFromHwnd")
	procUiaRaiseAutomationEvent                = uiacore.NewProc("UiaRaiseAutomationEvent")
	procUiaRaiseAutomationPropertyChangedEvent = uiacore.NewProc("UiaRaiseAutomationPropertyChangedEvent")
	procUiaRaiseStructureChangedEvent          = uiacore.NewProc("UiaRaiseStructureChangedEvent")
	procUiaClientsAreListening                 = uiacore.NewProc("UiaClientsAreListening")
	procUiaDisconnectProvider                  = uiacore.NewProc("UiaDisconnectProvider")

	procSysAllocStringLen    = oleaut32.NewProc("SysAllocStringLen")
	procSafeArrayCreateVec   = oleaut32.NewProc("SafeArrayCreateVector")
	procSafeArrayPutElement  = oleaut32.NewProc("SafeArrayPutElement")
	procVariantClear         = oleaut32.NewProc("VariantClear")
	procGetProcessHeap       = kernel32.NewProc("GetProcessHeap")
	procHeapAlloc            = kernel32.NewProc("HeapAlloc")
	procHeapFree             = kernel32.NewProc("HeapFree")
	procVirtualAlloc         = kernel32.NewProc("VirtualAlloc")
	procVirtualProtect       = kernel32.NewProc("VirtualProtect")
	procFlushInstructionCach = kernel32.NewProc("FlushInstructionCache")
	procGetCurrentProcess    = kernel32.NewProc("GetCurrentProcess")
)

// HRESULTs.
const (
	hrOK                = 0
	hrFalse             = 1
	hrNoInterface       = 0x80004002
	hrPointer           = 0x80004003
	hrFail              = 0x80004005
	hrInvalidArg        = 0x80070057
	uiaENotAvailable    = 0x80040201
	uiaENotEnabled      = 0x80040200
	uiaEInvalidOp       = 0x80131509
	wmGetObject         = 0x003D
	uiaRootObjectID     = -25
	providerServerSide  = 1
	vtEmpty             = 0
	vtI4                = 3
	vtR8                = 5
	vtBSTR              = 8
	vtBool              = 11
	vtUnknown           = 13
	vtArray             = 0x2000
	heapZeroMemory      = 8
	memCommitReserve    = 0x3000
	pageReadWrite       = 0x04
	pageExecuteRead     = 0x20
	maxSetValueChars    = 1 << 20
	maxProvidersAlive   = 1 << 20
	navParent           = 0
	navNextSibling      = 1
	navPreviousSibling  = 2
	navFirstChild       = 3
	navLastChild        = 4
	uiaSlotSize         = 2 * unsafe.Sizeof(uintptr(0))
	uiaVariantBaseBytes = 16
)

// Interfaces of a provider object (slot indexes).
const (
	ifSimple = iota
	ifFragment
	ifRoot
	ifInvoke
	ifValue
	ifToggle
	ifExpand
	ifSelItem
	ifRange
	ifSelection
	ifScrollItem
	numIfaces
)

type comGUID struct {
	D1     uint32
	D2, D3 uint16
	D4     [8]byte
}

func mkGUID(d1 uint32, d2, d3 uint16, d4 ...byte) comGUID {
	g := comGUID{D1: d1, D2: d2, D3: d3}
	copy(g.D4[:], d4)
	return g
}

var (
	iidUnknown = mkGUID(0x00000000, 0x0000, 0x0000, 0xC0, 0, 0, 0, 0, 0, 0, 0x46)
	ifaceIIDs  = [numIfaces]comGUID{
		ifSimple:     mkGUID(0xd6dd68d1, 0x86fd, 0x4332, 0x86, 0x66, 0x9a, 0xbe, 0xde, 0xa2, 0xd2, 0x4c),
		ifFragment:   mkGUID(0xf7063da8, 0x8359, 0x439c, 0x92, 0x97, 0xbb, 0xc5, 0x29, 0x9a, 0x7d, 0x87),
		ifRoot:       mkGUID(0x620ce2a5, 0xab8f, 0x40a9, 0x86, 0xcb, 0xde, 0x3c, 0x75, 0x59, 0x9b, 0x58),
		ifInvoke:     mkGUID(0x54fcb24b, 0xe18e, 0x47a2, 0xb4, 0xd3, 0xec, 0xcb, 0xe7, 0x75, 0x99, 0xa2),
		ifValue:      mkGUID(0xc7935180, 0x6fb3, 0x4201, 0xb1, 0x74, 0x7d, 0xf7, 0x3a, 0xdb, 0xf6, 0x4a),
		ifToggle:     mkGUID(0x56d00bd0, 0xc4f4, 0x433c, 0xa8, 0x36, 0x1a, 0x52, 0xa5, 0x7e, 0x08, 0x92),
		ifExpand:     mkGUID(0xd847d3a5, 0xcab0, 0x4a98, 0x8c, 0x32, 0xec, 0xb4, 0x5c, 0x59, 0xad, 0x24),
		ifSelItem:    mkGUID(0x2acad808, 0xb2d4, 0x452d, 0xa4, 0x07, 0x91, 0xff, 0x1a, 0xd1, 0x67, 0xb2),
		ifRange:      mkGUID(0x36dc7aef, 0x33e6, 0x4691, 0xaf, 0xe1, 0x2b, 0xe7, 0x27, 0x4b, 0x3d, 0x33),
		ifSelection:  mkGUID(0xfb8b03af, 0x3bdf, 0x48d4, 0xbd, 0x36, 0x1a, 0x65, 0x79, 0x3b, 0xe1, 0x68),
		ifScrollItem: mkGUID(0x2360c714, 0x4bf1, 0x4b26, 0xba, 0x65, 0x9b, 0x21, 0x31, 0x61, 0x27, 0xeb),
	}
	// pattern id served by each pattern interface
	ifacePattern = [numIfaces]int32{
		ifInvoke: patInvoke, ifValue: patValue, ifToggle: patToggle, ifExpand: patExpandCollapse,
		ifSelItem: patSelectionItem, ifRange: patRangeValue, ifSelection: patSelection, ifScrollItem: patScrollItem,
	}
)

func patternIface(pat int32) int {
	for i, p := range ifacePattern {
		if p != 0 && p == pat {
			return i
		}
	}
	return -1
}

// uiaVariant is a VARIANT (16 bytes on 386, 24 on 64-bit).
type uiaVariant struct {
	vt  uint16
	_   [3]uint16
	val uint64
	_   [uiaVariantPad]byte
}

// --- provider objects ---

// uiaProv is one provider object. Its COM identity is a block of
// numIfaces slots in process-heap memory.
type uiaProv struct {
	id   uint32
	mem  uintptr
	refs int32 // guarded by uiaReg
	b    *uiaBridge
	ref  a11y.NodeRef
	root bool
}

func (p *uiaProv) iface(i int) uintptr { return p.mem + uintptr(i)*uiaSlotSize }

type provKey struct {
	b    *uiaBridge
	ref  a11y.NodeRef
	root bool
}

var uiaReg = struct {
	sync.Mutex
	next  uint32
	slots map[uintptr]uintptr // slot address -> packed key (validates every this pointer)
	byID  map[uint32]*uiaProv
	byKey map[provKey]*uiaProv
}{slots: map[uintptr]uintptr{}, byID: map[uint32]*uiaProv{}, byKey: map[provKey]*uiaProv{}}

// getProv returns the provider of (b, ref, root) with one reference held
// by the caller, creating it if needed (nil on allocation failure).
func getProv(b *uiaBridge, ref a11y.NodeRef, root bool) *uiaProv {
	if !uiaInit() {
		return nil
	}
	k := provKey{b, ref, root}
	uiaReg.Lock()
	defer uiaReg.Unlock()
	if p := uiaReg.byKey[k]; p != nil {
		p.refs++
		return p
	}
	if len(uiaReg.byID) >= maxProvidersAlive {
		return nil
	}
	heap, _, _ := procGetProcessHeap.Call()
	mem, _, _ := procHeapAlloc.Call(heap, heapZeroMemory, uintptr(numIfaces)*uiaSlotSize)
	if mem == 0 {
		return nil
	}
	uiaReg.next++
	if uiaReg.next >= 1<<(32-uiaIfaceBits) {
		uiaReg.next = 1
	}
	for uiaReg.byID[uiaReg.next] != nil {
		uiaReg.next++
	}
	p := &uiaProv{id: uiaReg.next, mem: mem, refs: 1, b: b, ref: ref, root: root}
	slots := unsafe.Slice((*uintptr)(ptrFromUintptr(mem)), 2*numIfaces)
	for i := 0; i < numIfaces; i++ {
		slots[2*i] = uiaVtables[i]
		key := packSlotKey(p.id, i)
		slots[2*i+1] = key
		uiaReg.slots[p.iface(i)] = key
	}
	uiaReg.byID[p.id] = p
	uiaReg.byKey[k] = p
	return p
}

// lookup maps an interface pointer handed back by UIA to its provider.
func lookupThis(this uintptr) (*uiaProv, int) {
	uiaReg.Lock()
	defer uiaReg.Unlock()
	key, ok := uiaReg.slots[this]
	if !ok {
		return nil, -1
	}
	id, i := unpackSlotKey(key)
	return uiaReg.byID[id], i
}

func (p *uiaProv) addRef() int32 {
	uiaReg.Lock()
	defer uiaReg.Unlock()
	p.refs++
	return p.refs
}

func (p *uiaProv) release() int32 {
	uiaReg.Lock()
	defer uiaReg.Unlock()
	if p.refs <= 0 {
		return 0
	}
	p.refs--
	if p.refs > 0 {
		return p.refs
	}
	for i := 0; i < numIfaces; i++ {
		delete(uiaReg.slots, p.iface(i))
	}
	delete(uiaReg.byID, p.id)
	if uiaReg.byKey[provKey{p.b, p.ref, p.root}] == p {
		delete(uiaReg.byKey, provKey{p.b, p.ref, p.root})
	}
	heap, _, _ := procGetProcessHeap.Call()
	procHeapFree.Call(heap, 0, p.mem)
	p.mem = 0
	return 0
}

// --- vtables ---

var (
	uiaOnce    sync.Once
	uiaOK      bool
	uiaVtables [numIfaces]uintptr
	// vtable memory: plain Go globals (never moved or collected)
	vtSimple    [7]uintptr
	vtFragment  [9]uintptr
	vtRoot      [5]uintptr
	vtInvoke    [4]uintptr
	vtValue     [6]uintptr
	vtToggle    [5]uintptr
	vtExpand    [6]uintptr
	vtSelItem   [8]uintptr
	vtRange     [10]uintptr
	vtSelection [6]uintptr
	vtScroll    [4]uintptr
)

// uiaInit builds the vtables (once). It fails when uiautomationcore.dll
// is missing or the double-argument thunks cannot be built.
func uiaInit() bool {
	uiaOnce.Do(func() {
		if uiacore.Load() != nil || oleaut32.Load() != nil {
			return
		}
		qi := syscall.NewCallback(uiaQueryInterface)
		ar := syscall.NewCallback(uiaAddRef)
		rl := syscall.NewCallback(uiaRelease)
		unk := func(v []uintptr, methods ...uintptr) uintptr {
			v[0], v[1], v[2] = qi, ar, rl
			copy(v[3:], methods)
			return uintptr(unsafe.Pointer(&v[0]))
		}
		fromPoint := syscall.NewCallback(uiaFromPointCB)
		if code := uiaFromPointThunkCode(fromPoint); code != nil {
			if fromPoint = makeThunk(code); fromPoint == 0 {
				return
			}
		}
		rangeSet := syscall.NewCallback(uiaRangeSetCB)
		if code := uiaSetDoubleThunkCode(rangeSet); code != nil {
			if rangeSet = makeThunk(code); rangeSet == 0 {
				return
			}
		}
		cb := syscall.NewCallback
		uiaVtables[ifSimple] = unk(vtSimple[:], cb(uiaProviderOptions), cb(uiaGetPatternProvider),
			cb(uiaGetPropertyValue), cb(uiaHostRawElementProvider))
		uiaVtables[ifFragment] = unk(vtFragment[:], cb(uiaNavigate), cb(uiaGetRuntimeID), cb(uiaBoundingRect),
			cb(uiaEmbeddedRoots), cb(uiaSetFocus), cb(uiaFragmentRoot))
		uiaVtables[ifRoot] = unk(vtRoot[:], fromPoint, cb(uiaGetFocus))
		uiaVtables[ifInvoke] = unk(vtInvoke[:], cb(uiaInvoke))
		uiaVtables[ifValue] = unk(vtValue[:], cb(uiaValueSet), cb(uiaValueGet), cb(uiaValueIsReadOnlyCB))
		uiaVtables[ifToggle] = unk(vtToggle[:], cb(uiaToggle), cb(uiaToggleStateGet))
		uiaVtables[ifExpand] = unk(vtExpand[:], cb(uiaExpand), cb(uiaCollapse), cb(uiaExpandStateGet))
		uiaVtables[ifSelItem] = unk(vtSelItem[:], cb(uiaSelect), cb(uiaAddToSelection), cb(uiaRemoveFromSelection),
			cb(uiaIsSelected), cb(uiaSelectionContainerCB))
		uiaVtables[ifRange] = unk(vtRange[:], rangeSet, cb(uiaRangeValue), cb(uiaRangeReadOnly),
			cb(uiaRangeMax), cb(uiaRangeMin), cb(uiaRangeLarge), cb(uiaRangeSmall))
		uiaVtables[ifSelection] = unk(vtSelection[:], cb(uiaGetSelection), cb(uiaCanSelectMultiple),
			cb(uiaSelectionRequired))
		uiaVtables[ifScrollItem] = unk(vtScroll[:], cb(uiaScrollIntoView))
		uiaOK = true
	})
	return uiaOK
}

// makeThunk copies machine code into an executable page.
func makeThunk(code []byte) uintptr {
	mem, _, _ := procVirtualAlloc.Call(0, uintptr(len(code)), memCommitReserve, pageReadWrite)
	if mem == 0 {
		return 0
	}
	copy(unsafe.Slice((*byte)(ptrFromUintptr(mem)), len(code)), code)
	var old uint32
	if r, _, _ := procVirtualProtect.Call(mem, uintptr(len(code)), pageExecuteRead, uintptr(unsafe.Pointer(&old))); r == 0 {
		return 0
	}
	proc, _, _ := procGetCurrentProcess.Call()
	procFlushInstructionCach.Call(proc, mem, uintptr(len(code)))
	return mem
}

func appendU64(b []byte, v uint64) []byte {
	for i := 0; i < 8; i++ {
		b = append(b, byte(v>>(8*i)))
	}
	return b
}

func f64frombits(b uint64) float64 { return math.Float64frombits(b) }

// --- IUnknown ---

func uiaQueryInterface(this, riid, ppv uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	if ppv == 0 {
		return hrPointer
	}
	putPtr(ppv, 0)
	p, _ := lookupThis(this)
	if p == nil || riid == 0 {
		return hrNoInterface
	}
	g := *(*comGUID)(ptrFromUintptr(riid))
	want := -1
	if g == iidUnknown {
		want = ifSimple
	} else {
		for i, iid := range ifaceIIDs {
			if g == iid {
				want = i
				break
			}
		}
	}
	switch {
	case want < 0:
		return hrNoInterface
	case want == ifRoot && !p.root:
		return hrNoInterface
	case ifacePattern[want] != 0:
		n, ok := p.b.node(p)
		if !ok || !uiaHasPattern(&n, ifacePattern[want]) {
			return hrNoInterface
		}
	}
	p.addRef()
	putPtr(ppv, p.iface(want))
	return hrOK
}

func uiaAddRef(this uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	p, _ := lookupThis(this)
	if p == nil {
		return 0
	}
	return uintptr(p.addRef())
}

func uiaRelease(this uintptr) (ret uintptr) {
	defer recoverHR(&ret)
	p, _ := lookupThis(this)
	if p == nil {
		return 0
	}
	return uintptr(p.release())
}

// --- helpers ---

func recoverHR(ret *uintptr) {
	if r := recover(); r != nil {
		*ret = hrFail
	}
}

func putPtr(pp, v uintptr) { *(*uintptr)(ptrFromUintptr(pp)) = v }

func putI32(p uintptr, v int32) { *(*int32)(ptrFromUintptr(p)) = v }

func putF64(p uintptr, v float64) { *(*float64)(ptrFromUintptr(p)) = v }

func putBool(p uintptr, v bool) {
	var i int32
	if v {
		i = 1
	}
	putI32(p, i)
}

func sysAllocString(s string) uintptr {
	u := utf16.Encode([]rune(clipUIAString(s)))
	if len(u) == 0 {
		r, _, _ := procSysAllocStringLen.Call(0, 0)
		return r
	}
	r, _, _ := procSysAllocStringLen.Call(uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)))
	return r
}

// readWString reads a NUL-terminated UTF-16 string from client memory,
// at most maxSetValueChars units.
func readWString(p uintptr) string {
	if p == 0 {
		return ""
	}
	var u []uint16
	for i := 0; i < maxSetValueChars; i++ {
		c := *(*uint16)(ptrFromUintptr(p + uintptr(2*i)))
		if c == 0 {
			break
		}
		u = append(u, c)
	}
	return string(utf16.Decode(u))
}

func variantAt(p uintptr) *uiaVariant { return (*uiaVariant)(ptrFromUintptr(p)) }

func (v *uiaVariant) clear() {
	*v = uiaVariant{}
}

func (v *uiaVariant) setStr(s string) {
	v.clear()
	v.vt = vtBSTR
	v.val = uint64(sysAllocString(s))
}

func (v *uiaVariant) setI4(i int32) {
	v.clear()
	v.vt = vtI4
	v.val = uint64(uint32(i))
}

func (v *uiaVariant) setBool(b bool) {
	v.clear()
	v.vt = vtBool
	if b {
		v.val = 0xFFFF
	}
}

func (v *uiaVariant) setR8(f float64) {
	v.clear()
	v.vt = vtR8
	v.val = math.Float64bits(f)
}

func (v *uiaVariant) setUnknown(punk uintptr) {
	v.clear()
	if punk != 0 {
		v.vt = vtUnknown
		v.val = uint64(punk)
	}
}

func (v *uiaVariant) setArray(vt uint16, psa uintptr) {
	v.clear()
	if psa != 0 {
		v.vt = vtArray | vt
		v.val = uint64(psa)
	}
}

// safeArrayI4 builds a SAFEARRAY of VT_I4.
func safeArrayI4(vals []int32) uintptr {
	psa, _, _ := procSafeArrayCreateVec.Call(vtI4, 0, uintptr(len(vals)))
	if psa == 0 {
		return 0
	}
	for i := range vals {
		idx := int32(i)
		procSafeArrayPutElement.Call(psa, uintptr(unsafe.Pointer(&idx)), uintptr(unsafe.Pointer(&vals[i])))
	}
	return psa
}

// safeArrayProviders builds a SAFEARRAY of VT_UNKNOWN from providers
// (each released after insertion: the array holds its own reference).
func safeArrayProviders(ps []*uiaProv, iface int) uintptr {
	psa, _, _ := procSafeArrayCreateVec.Call(vtUnknown, 0, uintptr(len(ps)))
	for i, p := range ps {
		if psa != 0 {
			idx := int32(i)
			procSafeArrayPutElement.Call(psa, uintptr(unsafe.Pointer(&idx)), p.iface(iface))
		}
		p.release()
	}
	return psa
}
