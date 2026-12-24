//go:build windows && !nogpu

package helper

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	procGetProcessWindowStation = moduser32.NewProc("GetProcessWindowStation")
	procGetThreadDesktop        = moduser32.NewProc("GetThreadDesktop")
	procGetSecurityInfo         = modadvapi32.NewProc("GetSecurityInfo")
	procSetEntriesInAclW        = modadvapi32.NewProc("SetEntriesInAclW")
	procLocalFree               = modkernel32.NewProc("LocalFree")
	procGetCurrentThreadId      = modkernel32.NewProc("GetCurrentThreadId")
)

// Rights granted to the helper on the window station and desktop when it
// needs user32 (D3D11 for DXVA): read attributes, global atoms (the job
// still restricts them), enumerate; on the desktop read objects, create
// windows and menus, enumerate. Never hooks, journaling, writing other
// windows' objects, switching desktops, the clipboard or exit windows.
const (
	winstaHelperAccess  = 0x1 | 0x2 | 0x20 | 0x100 | 0x200
	desktopHelperAccess = 0x1 | 0x2 | 0x4 | 0x40
)

// explicitAccess is EXPLICIT_ACCESS_W with a TRUSTEE_W holding a SID.
type explicitAccess struct {
	access      uint32
	mode        int32 // GRANT_ACCESS = 1
	inheritance uint32
	trustee     struct {
		multiple   uintptr
		multipleOp int32
		form       int32 // TRUSTEE_IS_SID = 0
		typ        int32 // TRUSTEE_IS_UNKNOWN = 0
		sid        *syscall.SID
	}
}

// grantUserObject adds access-allowed entries for sids to the DACL of a
// window station or desktop handle (merged with existing entries of the
// same SIDs, so repeated grants do not grow the DACL).
func grantUserObject(h uintptr, sids []*syscall.SID, access uint32) error {
	const seWindowObject, daclInfo = 7, 0x4
	var dacl, sd uintptr
	r, _, _ := procGetSecurityInfo.Call(h, seWindowObject, daclInfo, 0, 0, uintptr(unsafe.Pointer(&dacl)), 0, uintptr(unsafe.Pointer(&sd)))
	if r != 0 {
		return fmt.Errorf("GetSecurityInfo: %w", syscall.Errno(r))
	}
	defer procLocalFree.Call(sd)
	ea := make([]explicitAccess, len(sids))
	for i, s := range sids {
		ea[i].access, ea[i].mode = access, 1
		ea[i].trustee.sid = s
	}
	var newDacl uintptr
	r, _, _ = procSetEntriesInAclW.Call(uintptr(len(ea)), uintptr(unsafe.Pointer(&ea[0])), dacl, uintptr(unsafe.Pointer(&newDacl)))
	if r != 0 {
		return fmt.Errorf("SetEntriesInAcl: %w", syscall.Errno(r))
	}
	defer procLocalFree.Call(newDacl)
	r, _, _ = procSetSecurityInfo.Call(h, seWindowObject, daclInfo, 0, 0, newDacl, 0)
	if r != 0 {
		return fmt.Errorf("SetSecurityInfo: %w", syscall.Errno(r))
	}
	return nil
}

// grantDesktop lets a helper with the given package and restricting SIDs
// initialise user32 on the browser's window station and desktop.
func grantDesktop(sids []*syscall.SID) error {
	if err := procGetProcessWindowStation.Find(); err != nil {
		return err
	}
	ws, _, e := procGetProcessWindowStation.Call()
	if ws == 0 {
		return fmt.Errorf("GetProcessWindowStation: %w", boolErr(0, e))
	}
	tid, _, _ := procGetCurrentThreadId.Call()
	desk, _, e := procGetThreadDesktop.Call(tid)
	if desk == 0 {
		return fmt.Errorf("GetThreadDesktop: %w", boolErr(0, e))
	}
	if err := grantUserObject(ws, sids, winstaHelperAccess); err != nil {
		return fmt.Errorf("window station: %w", err)
	}
	if err := grantUserObject(desk, sids, desktopHelperAccess); err != nil {
		return fmt.Errorf("desktop: %w", err)
	}
	return nil
}
