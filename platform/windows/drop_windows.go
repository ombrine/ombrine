//go:build windows

package windows

// File (and text/URL) drops from other applications: an OLE IDropTarget
// registered on the window (RegisterDragDrop) turns DragEnter/DragOver/
// DragLeave/Drop into ptypes.DragEvent. The data object belongs to the
// drag source (another process): every block read from it is bounded by
// its GlobalSize and decoded by the portable, tested decoders in
// filedialog_portable.go. When OLE cannot be initialised on the window
// thread (or every target slot is in use) the window falls back to
// DragAcceptFiles + WM_DROPFILES, which only reports the drop itself:
// Enter, Over and Drop are then synthesised at the drop point.
//
// The target objects live in a fixed global array (OLE keeps raw
// pointers to them, and Go never moves globals); the callbacks validate
// their this pointer against it. All IDropTarget calls arrive on the
// window thread (an STA), so the per-slot drag state needs no locking
// beyond the owner lookup.

import (
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"browser/platform/internal/ptypes"
)

var (
	procOleInitialize            = ole32.NewProc("OleInitialize")
	procOleUninitialize          = ole32.NewProc("OleUninitialize")
	procRegisterDragDrop         = ole32.NewProc("RegisterDragDrop")
	procRevokeDragDrop           = ole32.NewProc("RevokeDragDrop")
	procReleaseStgMedium         = ole32.NewProc("ReleaseStgMedium")
	procRegisterClipboardFormatW = user32.NewProc("RegisterClipboardFormatW")
	procDragAcceptFiles          = shell32.NewProc("DragAcceptFiles")
	procDragQueryFileW           = shell32.NewProc("DragQueryFileW")
	procDragQueryPoint           = shell32.NewProc("DragQueryPoint")
	procDragFinish               = shell32.NewProc("DragFinish")
)

const (
	maxDropSlots   = 256
	wmDropFiles    = 0x0233
	tymedHGlobal   = 1
	dvaspectContnt = 1
)

var iidIDropTarget = mkCapGUID(0x00000122, 0x0000, 0x0000, 0xC0, 0, 0, 0, 0, 0, 0, 0x46)

// formatEtc is FORMATETC; stgMedium is STGMEDIUM.
type formatEtc struct {
	cf     uint16
	ptd    uintptr
	aspect uint32
	lindex int32
	tymed  uint32
}

type stgMedium struct {
	tymed  uint32
	data   uintptr
	unkRel uintptr
}

type dropObj struct {
	vtbl *[7]uintptr
	refs int32
	slot int32
}

// dropState is the window-thread state of the drag over one window.
type dropState struct {
	in       bool
	usable   bool
	files    []string
	lastX    int
	lastY    int
	lastMods ptypes.Mods
}

var (
	dropMu     sync.Mutex // guards dropOwners
	dropObjs   [maxDropSlots]dropObj
	dropOwners [maxDropSlots]*Window
	dropStates [maxDropSlots]dropState
	dropVtbl   [7]uintptr
	dropOnce   sync.Once
	cfURLW     atomic.Uint32 // "UniformResourceLocatorW"

	// per-window registration (window thread)
	dropRegMu sync.Mutex
	dropReg   = map[*Window]*dropRegistration{}
)

type dropRegistration struct {
	slot     int // -1: WM_DROPFILES fallback
	ole      bool
	fallback bool
}

func dropFrom(this uintptr) (int, *Window) {
	base := uintptr(unsafe.Pointer(&dropObjs[0]))
	sz := unsafe.Sizeof(dropObj{})
	if this < base || this >= base+sz*maxDropSlots || (this-base)%sz != 0 {
		return -1, nil
	}
	i := int((this - base) / sz)
	dropMu.Lock()
	w := dropOwners[i]
	dropMu.Unlock()
	return i, w
}

func initDropVtbl() {
	dropVtbl[0] = syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
		if ppv == 0 {
			return hrPointer
		}
		out := (*uintptr)(ptrFromUintptr(ppv))
		if i, _ := dropFrom(this); i >= 0 && riid != 0 {
			g := *(*capGUID)(ptrFromUintptr(riid))
			if g == capIIDUnknown || g == iidIDropTarget {
				atomic.AddInt32(&dropObjs[i].refs, 1)
				*out = this
				return sOK
			}
		}
		*out = 0
		return eNoInterface
	})
	dropVtbl[1] = syscall.NewCallback(func(this uintptr) uintptr {
		if i, _ := dropFrom(this); i >= 0 {
			return uintptr(atomic.AddInt32(&dropObjs[i].refs, 1))
		}
		return 1
	})
	dropVtbl[2] = syscall.NewCallback(func(this uintptr) uintptr {
		if i, _ := dropFrom(this); i >= 0 {
			if n := atomic.AddInt32(&dropObjs[i].refs, -1); n >= 0 {
				return uintptr(n)
			}
			atomic.StoreInt32(&dropObjs[i].refs, 0)
		}
		return 0
	})
	if unsafe.Sizeof(uintptr(0)) == 8 {
		// POINTL (8 bytes) arrives by value in one register.
		dropVtbl[3] = syscall.NewCallback(func(this, data, keys, pt, effect uintptr) uintptr {
			x, y := unpackPointL(uint64(pt))
			return dropCallback(this, ptypes.DragEnter, data, keys, x, y, effect)
		})
		dropVtbl[4] = syscall.NewCallback(func(this, keys, pt, effect uintptr) uintptr {
			x, y := unpackPointL(uint64(pt))
			return dropCallback(this, ptypes.DragOver, 0, keys, x, y, effect)
		})
		dropVtbl[6] = syscall.NewCallback(func(this, data, keys, pt, effect uintptr) uintptr {
			x, y := unpackPointL(uint64(pt))
			return dropCallback(this, ptypes.DragDrop, data, keys, x, y, effect)
		})
	} else {
		dropVtbl[3] = syscall.NewCallback(func(this, data, keys, x, y, effect uintptr) uintptr {
			return dropCallback(this, ptypes.DragEnter, data, keys, int(int32(x)), int(int32(y)), effect)
		})
		dropVtbl[4] = syscall.NewCallback(func(this, keys, x, y, effect uintptr) uintptr {
			return dropCallback(this, ptypes.DragOver, 0, keys, int(int32(x)), int(int32(y)), effect)
		})
		dropVtbl[6] = syscall.NewCallback(func(this, data, keys, x, y, effect uintptr) uintptr {
			return dropCallback(this, ptypes.DragDrop, data, keys, int(int32(x)), int(int32(y)), effect)
		})
	}
	dropVtbl[5] = syscall.NewCallback(func(this uintptr) uintptr {
		return dropCallback(this, ptypes.DragLeave, 0, 0, 0, 0, 0)
	})
	for i := range dropObjs {
		dropObjs[i].vtbl = &dropVtbl
		dropObjs[i].slot = int32(i)
	}
	if r, _, _ := procRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(utf16Ptr("UniformResourceLocatorW", 64)))); r != 0 {
		cfURLW.Store(uint32(r))
	}
}

// dropCallback handles the four IDropTarget methods.
func dropCallback(this uintptr, kind ptypes.DragKind, data, keys uintptr, sx, sy int, effect uintptr) (ret uintptr) {
	i, w := dropFrom(this)
	var allowed uint32
	if effect != 0 {
		// default answer, also for panics and unknown targets
		allowed = *(*uint32)(ptrFromUintptr(effect))
		*(*uint32)(ptrFromUintptr(effect)) = dropEffectNone
	}
	if w == nil {
		return sOK
	}
	defer func() {
		if r := recover(); r != nil {
			w.notePanic(r)
			ret = sOK
		}
	}()
	st := &dropStates[i]
	x, y := sx, sy
	if kind != ptypes.DragLeave {
		pt := point{int32(sx), int32(sy)}
		procScreenToClient.Call(w.hwnd, uintptr(unsafe.Pointer(&pt)))
		x, y = int(pt.X), int(pt.Y)
	}
	mods := keyStateMods(uint32(keys))
	ev := ptypes.DragEvent{Kind: kind, X: x, Y: y, Mods: mods}
	switch kind {
	case ptypes.DragEnter:
		*st = dropState{in: true}
		st.files = dataObjectFiles(data)
		st.usable = len(st.files) > 0 || dataObjectHas(data, dragCFText) || dataObjectHas(data, uint16(cfURLW.Load()))
	case ptypes.DragOver:
		if !st.in {
			return sOK
		}
	case ptypes.DragLeave:
		if st.in {
			w.emit(ev)
		}
		*st = dropState{}
		return sOK
	case ptypes.DragDrop:
		if f := dataObjectFiles(data); len(f) > 0 {
			st.files = f
		}
		ev.Text = dataObjectText(data, dragCFText)
		if cf := uint16(cfURLW.Load()); cf != 0 {
			ev.URIs = splitDropURLs(dataObjectText(data, cf), ptypes.MaxDragFiles)
		}
		st.usable = st.usable || len(st.files) > 0 || ev.Text != "" || len(ev.URIs) > 0
	}
	ev.HasFiles, ev.Files = len(st.files) > 0, st.files
	// OLE repeats DragOver while the pointer rests: only changes are sent
	if kind != ptypes.DragOver || x != st.lastX || y != st.lastY || mods != st.lastMods {
		w.emit(ev)
	}
	st.lastX, st.lastY, st.lastMods = x, y, mods
	if effect != 0 {
		p := (*uint32)(ptrFromUintptr(effect))
		*p = chooseDropEffect(allowed, st.usable)
	}
	if kind == ptypes.DragDrop {
		*st = dropState{}
	}
	return sOK
}

// dataObjectHas asks the data object whether it offers cf as HGLOBAL.
func dataObjectHas(data uintptr, cf uint16) bool {
	if data == 0 || cf == 0 {
		return false
	}
	fe := formatEtc{cf: cf, aspect: dvaspectContnt, lindex: -1, tymed: tymedHGlobal}
	return comCall(data, vtDOQueryGetData, uintptr(unsafe.Pointer(&fe))) == sOK
}

// dataObjectBytes copies the HGLOBAL of format cf (at most maxDropBytes).
func dataObjectBytes(data uintptr, cf uint16) []byte {
	if data == 0 || cf == 0 {
		return nil
	}
	fe := formatEtc{cf: cf, aspect: dvaspectContnt, lindex: -1, tymed: tymedHGlobal}
	var sm stgMedium
	if hr := comCall(data, vtDOGetData, uintptr(unsafe.Pointer(&fe)), uintptr(unsafe.Pointer(&sm))); failed(hr) {
		return nil
	}
	defer procReleaseStgMedium.Call(uintptr(unsafe.Pointer(&sm)))
	if sm.tymed != tymedHGlobal || sm.data == 0 {
		return nil
	}
	return globalBytes(sm.data)
}

// globalBytes copies an HGLOBAL's contents, bounded by maxDropBytes.
func globalBytes(h uintptr) []byte {
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		return nil
	}
	defer procGlobalUnlock.Call(h)
	size, _, _ := procGlobalSize.Call(h)
	if size > maxDropBytes {
		size = maxDropBytes
	}
	out := make([]byte, size)
	copy(out, unsafe.Slice((*byte)(ptrFromUintptr(p)), size))
	return out
}

func dataObjectFiles(data uintptr) []string {
	return decodeHDROP(dataObjectBytes(data, dragCFHDrop), ptypes.MaxDragFiles)
}

func dataObjectText(data uintptr, cf uint16) string {
	return decodeUTF16Z(dataObjectBytes(data, cf), maxDropTextRune)
}

// initDrop registers the window as a drop target (window thread, after
// the HWND exists). endDrop undoes it when the thread ends.
func (w *Window) initDrop(hwnd uintptr) {
	reg := &dropRegistration{slot: -1}
	dropRegMu.Lock()
	dropReg[w] = reg
	dropRegMu.Unlock()
	dropOnce.Do(initDropVtbl)
	if hr, _, _ := procOleInitialize.Call(0); !failed(hr) {
		reg.ole = true
		dropMu.Lock()
		for i := range dropOwners {
			if dropOwners[i] == nil && atomic.LoadInt32(&dropObjs[i].refs) == 0 {
				dropOwners[i] = w
				dropStates[i] = dropState{}
				reg.slot = i
				break
			}
		}
		dropMu.Unlock()
		if reg.slot >= 0 {
			obj := uintptr(unsafe.Pointer(&dropObjs[reg.slot]))
			if hr, _, _ := procRegisterDragDrop.Call(hwnd, obj); !failed(hr) {
				return
			}
			dropMu.Lock()
			dropOwners[reg.slot] = nil
			dropMu.Unlock()
			reg.slot = -1
		}
	}
	procDragAcceptFiles.Call(hwnd, 1)
	reg.fallback = true
}

// dropDestroyed revokes the drop target (WM_DESTROY, while the HWND is
// still valid).
func (w *Window) dropDestroyed(hwnd uintptr) {
	dropRegMu.Lock()
	reg := dropReg[w]
	dropRegMu.Unlock()
	if reg == nil {
		return
	}
	if reg.slot >= 0 {
		procRevokeDragDrop.Call(hwnd)
		dropMu.Lock()
		dropOwners[reg.slot] = nil
		dropStates[reg.slot] = dropState{}
		dropMu.Unlock()
		reg.slot = -1
	}
	if reg.fallback {
		procDragAcceptFiles.Call(hwnd, 0)
		reg.fallback = false
	}
}

// endDrop releases OLE for the window thread.
func (w *Window) endDrop() {
	dropRegMu.Lock()
	reg := dropReg[w]
	delete(dropReg, w)
	dropRegMu.Unlock()
	if reg == nil {
		return
	}
	if reg.slot >= 0 { // the loop ended without WM_DESTROY
		dropMu.Lock()
		dropOwners[reg.slot] = nil
		dropMu.Unlock()
	}
	if reg.ole {
		procOleUninitialize.Call()
	}
}

// onDropFiles handles WM_DROPFILES (fallback without OLE).
func (w *Window) onDropFiles(hdrop uintptr) uintptr {
	defer procDragFinish.Call(hdrop)
	var pt point
	procDragQueryPoint.Call(hdrop, uintptr(unsafe.Pointer(&pt)))
	n, _, _ := procDragQueryFileW.Call(hdrop, 0xFFFFFFFF, 0, 0)
	var files []string
	for i := uintptr(0); i < n && len(files) < ptypes.MaxDragFiles; i++ {
		l, _, _ := procDragQueryFileW.Call(hdrop, i, 0, 0)
		if l == 0 || l > maxDropPathLen {
			continue
		}
		buf := make([]uint16, l+1)
		if r, _, _ := procDragQueryFileW.Call(hdrop, i, uintptr(unsafe.Pointer(&buf[0])), l+1); r == 0 {
			continue
		}
		if p := syscall.UTF16ToString(buf); isAbsWinPath(p) {
			files = append(files, p)
		}
	}
	if len(files) == 0 {
		return 0
	}
	ev := ptypes.DragEvent{X: int(pt.X), Y: int(pt.Y), Mods: w.mods(), HasFiles: true, Files: files}
	for _, k := range []ptypes.DragKind{ptypes.DragEnter, ptypes.DragOver, ptypes.DragDrop} {
		ev.Kind = k
		w.emit(ev)
	}
	return 0
}
