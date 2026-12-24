//go:build windows

package windows

import (
	"testing"

	"browser/platform/internal/ptypes"
)

func TestCursorIDTable(t *testing.T) {
	stock := map[uintptr]bool{idcArrow: true, idcIBeam: true, idcWait: true, idcCross: true, idcSizeNWSE: true,
		idcSizeNESW: true, idcSizeWE: true, idcSizeNS: true, idcSizeAll: true, idcNo: true, idcHand: true,
		idcAppStarting: true, idcHelp: true}
	for c := ptypes.Cursor(0); int(c) < ptypes.NumCursors; c++ {
		id := cursorIDs[c]
		if c == ptypes.CursorNone {
			if id != 0 {
				t.Errorf("none: %d", id)
			}
			continue
		}
		if !stock[id] {
			t.Errorf("%v: %d is not a stock IDC_* cursor", c, id)
		}
	}
	for c, want := range map[ptypes.Cursor]uintptr{ptypes.CursorNoDrop: idcNo, ptypes.CursorCell: idcCross,
		ptypes.CursorVerticalText: idcIBeam, ptypes.CursorColResize: idcSizeWE, ptypes.CursorRowResize: idcSizeNS,
		ptypes.CursorNEResize: idcSizeNESW, ptypes.CursorSWResize: idcSizeNESW, ptypes.CursorNWResize: idcSizeNWSE,
		ptypes.CursorSEResize: idcSizeNWSE, ptypes.CursorEResize: idcSizeWE, ptypes.CursorNResize: idcSizeNS,
		ptypes.CursorAllScroll: idcSizeAll, ptypes.CursorProgress: idcAppStarting} {
		if cursorIDs[c] != want {
			t.Errorf("%v: %d, want %d", c, cursorIDs[c], want)
		}
	}
	// Every stock cursor loads.
	for id := range stock {
		if h, _, _ := procLoadCursorW.Call(0, id); h == 0 {
			t.Errorf("LoadCursorW(%d) failed", id)
		}
	}
}
