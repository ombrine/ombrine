//go:build windows

package windows

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"

	"browser/platform/internal/ptypes"
)

// Integration tests of the file dialogs and the drop target (real
// windows; run on Windows or under wine, see window_windows_test.go).

var (
	procFindWindowW     = user32.NewProc("FindWindowW")
	procIsWindowEnabled = user32.NewProc("IsWindowEnabled")
)

// --- a minimal IDataObject offering CF_HDROP and CF_UNICODETEXT ---------------

type fakeDataObj struct {
	vtbl *[12]uintptr
}

var (
	fakeDOOnce  sync.Once
	fakeDOVtbl  [12]uintptr
	fakeDO      fakeDataObj
	fakeDOMu    sync.Mutex
	fakeDOFiles []byte // DROPFILES block
	fakeDOText  string
)

func initFakeDataObj() {
	notImpl := syscall.NewCallback(func(this uintptr) uintptr { return 0x80004001 })
	for i := range fakeDOVtbl {
		fakeDOVtbl[i] = notImpl
	}
	fakeDOVtbl[0] = syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
		*(*uintptr)(ptrFromUintptr(ppv)) = this
		return 0
	})
	fakeDOVtbl[1] = syscall.NewCallback(func(this uintptr) uintptr { return 2 })
	fakeDOVtbl[2] = syscall.NewCallback(func(this uintptr) uintptr { return 1 })
	block := func(cf uint16) []byte {
		fakeDOMu.Lock()
		defer fakeDOMu.Unlock()
		switch cf {
		case dragCFHDrop:
			return fakeDOFiles
		case dragCFText:
			if fakeDOText == "" {
				return nil
			}
			var b []byte
			for _, u := range utf16.Encode([]rune(fakeDOText + "\x00")) {
				b = append(b, byte(u), byte(u>>8))
			}
			return b
		}
		return nil
	}
	fakeDOVtbl[vtDOGetData] = syscall.NewCallback(func(this, pfe, pmed uintptr) uintptr {
		fe := (*formatEtc)(ptrFromUintptr(pfe))
		b := block(fe.cf)
		if b == nil {
			return 0x80040064 // DV_E_FORMATETC
		}
		h, _, _ := procGlobalAlloc.Call(gmemMoveable, uintptr(len(b)))
		p, _, _ := procGlobalLock.Call(h)
		copy(unsafe.Slice((*byte)(ptrFromUintptr(p)), len(b)), b)
		procGlobalUnlock.Call(h)
		*(*stgMedium)(ptrFromUintptr(pmed)) = stgMedium{tymed: tymedHGlobal, data: h}
		return 0
	})
	fakeDOVtbl[vtDOQueryGetData] = syscall.NewCallback(func(this, pfe uintptr) uintptr {
		if block((*formatEtc)(ptrFromUintptr(pfe)).cf) == nil {
			return 1 // S_FALSE
		}
		return 0
	})
	fakeDO.vtbl = &fakeDOVtbl
}

func dropFilesBlock(paths ...string) []byte {
	b := make([]byte, dropFilesHeader)
	b[0] = dropFilesHeader
	b[16] = 1 // fWide
	for _, p := range append(paths, "") {
		for _, u := range utf16.Encode([]rune(p)) {
			b = append(b, byte(u), byte(u>>8))
		}
		b = append(b, 0, 0)
	}
	return b
}

func TestDropTarget(t *testing.T) {
	win := openTest(t, 300, 200)
	dropRegMu.Lock()
	reg := dropReg[win]
	dropRegMu.Unlock()
	if reg == nil {
		t.Fatal("no drop registration")
	}
	if reg.slot < 0 {
		t.Skip("OLE drop target not registered (WM_DROPFILES fallback)")
	}
	fakeDOOnce.Do(initFakeDataObj)
	fakeDOMu.Lock()
	fakeDOFiles = dropFilesBlock(`C:\tmp\a.txt`, `C:\tmp\b é.png`)
	fakeDOText = "hello"
	fakeDOMu.Unlock()

	target := uintptr(unsafe.Pointer(&dropObjs[reg.slot]))
	data := uintptr(unsafe.Pointer(&fakeDO))
	origin := point{}
	procClientToScreen.Call(win.hwnd, uintptr(unsafe.Pointer(&origin)))
	call := func(slot int, withData bool, keys uintptr, x, y int32) uint32 {
		effect := uint32(dropEffectCopy | dropEffectMove)
		var args []uintptr
		if withData {
			args = append(args, data)
		}
		args = append(args, keys)
		if unsafe.Sizeof(uintptr(0)) == 8 {
			args = append(args, uintptr(uint64(uint32(origin.X+x))|uint64(uint32(origin.Y+y))<<32))
		} else {
			args = append(args, uintptr(origin.X+x), uintptr(origin.Y+y))
		}
		args = append(args, uintptr(unsafe.Pointer(&effect)))
		if err := win.call(func() { comCall(target, slot, args...) }); err != nil {
			t.Fatal(err)
		}
		return effect
	}
	if e := call(3, true, dragKeyShift, 10, 20); e != dropEffectCopy {
		t.Errorf("DragEnter effect %d", e)
	}
	if e := call(4, false, 0, 30, 40); e != dropEffectCopy {
		t.Errorf("DragOver effect %d", e)
	}
	call(4, false, 0, 30, 40) // resting pointer: no event
	if e := call(6, true, 0, 31, 41); e != dropEffectCopy {
		t.Errorf("Drop effect %d", e)
	}
	evs := collect[ptypes.DragEvent](win, 500*time.Millisecond)
	if len(evs) != 3 {
		t.Fatalf("events %+v", evs)
	}
	if evs[0].Kind != ptypes.DragEnter || evs[0].X != 10 || evs[0].Y != 20 || evs[0].Mods != ptypes.ModShift ||
		!evs[0].HasFiles || len(evs[0].Files) != 2 || evs[0].Files[1] != `C:\tmp\b é.png` {
		t.Errorf("enter %+v", evs[0])
	}
	if evs[1].Kind != ptypes.DragOver || evs[1].X != 30 || evs[1].Y != 40 {
		t.Errorf("over %+v", evs[1])
	}
	if evs[2].Kind != ptypes.DragDrop || evs[2].Text != "hello" || len(evs[2].Files) != 2 || evs[2].X != 31 {
		t.Errorf("drop %+v", evs[2])
	}

	// nothing usable: effect none; leave is reported
	fakeDOMu.Lock()
	fakeDOFiles, fakeDOText = nil, ""
	fakeDOMu.Unlock()
	if e := call(3, true, 0, 5, 5); e != dropEffectNone {
		t.Errorf("empty drag effect %d", e)
	}
	if err := win.call(func() { comCall(target, 5) }); err != nil {
		t.Fatal(err)
	}
	evs = collect[ptypes.DragEvent](win, 300*time.Millisecond)
	if len(evs) != 2 || evs[0].HasFiles || evs[1].Kind != ptypes.DragLeave {
		t.Errorf("empty drag events %+v", evs)
	}
}

// findDialog waits for a top-level window titled title.
func findDialog(t *testing.T, title string) uintptr {
	t.Helper()
	p := utf16Ptr(title, 256)
	for i := 0; i < 100; i++ {
		if h, _, _ := procFindWindowW.Call(0, uintptr(unsafe.Pointer(p))); h != 0 {
			return h
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("dialog %q not found", title)
	return 0
}

func TestOpenFileDialogCancel(t *testing.T) {
	win := openTest(t, 300, 200)
	type res struct {
		paths []string
		err   error
	}
	ch := make(chan res, 2)
	const title = "ombrine open test"
	var inCall atomic.Bool
	inCall.Store(true)
	win.OpenFileDialog(ptypes.OpenFileOptions{Title: title, Multiple: true,
		Filters: []ptypes.FileFilter{{Name: "Images", Patterns: []string{"*.png"}}}}, func(p []string, err error) {
		if inCall.Load() {
			t.Error("reply ran inside the call")
		}
		ch <- res{p, err}
	})
	inCall.Store(false)
	// a second request while one is open is cancelled
	win.OpenFileDialog(ptypes.OpenFileOptions{}, func(p []string, err error) { ch <- res{p, err} })
	if r := <-ch; r.paths != nil || r.err != nil {
		t.Errorf("busy request: %+v", r)
	}
	dlg := findDialog(t, title)
	if en, _, _ := procIsWindowEnabled.Call(win.hwnd); en != 0 {
		t.Error("owner window not disabled while the dialog is open")
	}
	postMessage(dlg, wmClose, 0, 0)
	select {
	case r := <-ch:
		if r.paths != nil || r.err != nil {
			t.Errorf("cancel: %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no reply after closing the dialog")
	}
}

func TestSaveFileDialogAccept(t *testing.T) {
	win := openTest(t, 300, 200)
	dir := t.TempDir()
	if !isAbsWinPath(dir) { // wine with a Unix $TMPDIR
		d, err := os.MkdirTemp(os.Getenv("USERPROFILE"), "bgo-save")
		if err != nil {
			t.Skip(err)
		}
		dir = d
	}
	ch := make(chan string, 1)
	errc := make(chan error, 1)
	const title = "ombrine save test"
	win.SaveFileDialog(ptypes.SaveFileOptions{Title: title, Dir: dir, Name: "report",
		Filters: []ptypes.FileFilter{{Name: "PDF", Patterns: []string{"*.pdf"}}}}, func(p string, err error) {
		ch <- p
		errc <- err
	})
	dlg := findDialog(t, title)
	time.Sleep(300 * time.Millisecond)
	postMessage(dlg, 0x0111, 1, 0) // WM_COMMAND IDOK
	select {
	case p := <-ch:
		if err := <-errc; err != nil {
			t.Fatal(err)
		}
		if p == "" {
			t.Skip("the dialog did not accept IDOK (cancelled)")
		}
		if !strings.EqualFold(filepath.Clean(p), filepath.Join(dir, "report.pdf")) {
			t.Errorf("path %q, want %q", p, filepath.Join(dir, "report.pdf"))
		}
		if _, err := os.Stat(p); err == nil {
			t.Error("the dialog created the file")
		}
	case <-time.After(5 * time.Second):
		postMessage(dlg, wmClose, 0, 0)
		t.Fatal("no reply after IDOK")
	}
}
