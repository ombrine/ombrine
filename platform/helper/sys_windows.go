//go:build windows && !nogpu

package helper

// Windows system calls of the helper sandbox: restricted and AppContainer
// (lowbox) tokens, job objects, pagefile-backed sections and process
// mitigation policies. syscall plus hand-written lazy procs only (no cgo,
// no x/sys).

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

var (
	modkernel32 = syscall.NewLazyDLL("kernel32.dll")
	modadvapi32 = syscall.NewLazyDLL("advapi32.dll")
	modntdll    = syscall.NewLazyDLL("ntdll.dll")
	moduserenv  = syscall.NewLazyDLL("userenv.dll")
	moduser32   = syscall.NewLazyDLL("user32.dll")

	procCreateJobObjectW           = modkernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject    = modkernel32.NewProc("SetInformationJobObject")
	procQueryInformationJobObject  = modkernel32.NewProc("QueryInformationJobObject")
	procAssignProcessToJobObject   = modkernel32.NewProc("AssignProcessToJobObject")
	procTerminateJobObject         = modkernel32.NewProc("TerminateJobObject")
	procIsProcessInJob             = modkernel32.NewProc("IsProcessInJob")
	procSetProcessMitigationPolicy = modkernel32.NewProc("SetProcessMitigationPolicy")
	procSetErrorMode               = modkernel32.NewProc("SetErrorMode")
	procQueryPerformanceCounter    = modkernel32.NewProc("QueryPerformanceCounter")
	procQueryPerformanceFrequency  = modkernel32.NewProc("QueryPerformanceFrequency")
	procProcessIdToSessionId       = modkernel32.NewProc("ProcessIdToSessionId")
	procSetDefaultDllDirectories   = modkernel32.NewProc("SetDefaultDllDirectories")

	procCreateRestrictedToken = modadvapi32.NewProc("CreateRestrictedToken")
	procSetTokenInformation   = modadvapi32.NewProc("SetTokenInformation")
	procInitializeAcl         = modadvapi32.NewProc("InitializeAcl")
	procAddAccessAllowedAce   = modadvapi32.NewProc("AddAccessAllowedAce")
	procAdjustTokenPrivileges = modadvapi32.NewProc("AdjustTokenPrivileges") // probes
	procFreeSid               = modadvapi32.NewProc("FreeSid")
	procAddMandatoryAce       = modadvapi32.NewProc("AddMandatoryAce")
	procSetSecurityInfo       = modadvapi32.NewProc("SetSecurityInfo")
	procRegCreateKeyExW       = modadvapi32.NewProc("RegCreateKeyExW")
	procRegDeleteKeyW         = modadvapi32.NewProc("RegDeleteKeyW")

	procNtQuerySection      = modntdll.NewProc("NtQuerySection")
	procNtResumeProcess     = modntdll.NewProc("NtResumeProcess")
	procNtCreateLowBoxToken = modntdll.NewProc("NtCreateLowBoxToken")

	procDeriveAppContainerSid = moduserenv.NewProc("DeriveAppContainerSidFromAppContainerName")

	procOpenClipboard  = moduser32.NewProc("OpenClipboard")
	procCloseClipboard = moduser32.NewProc("CloseClipboard")
	procFindWindowW    = moduser32.NewProc("FindWindowW")
	procPostMessageW   = moduser32.NewProc("PostMessageW")
	procCreateDesktopW = moduser32.NewProc("CreateDesktopW")
	procCloseDesktop   = moduser32.NewProc("CloseDesktop")
)

const (
	// Token information classes and flags.
	tokenGroups           = 2
	tokenPrivileges       = 3
	tokenDefaultDacl      = 6
	tokenRestrictedSids   = 11
	tokenIntegrityLevel   = 25
	tokenIsAppContainer   = 29
	disableMaxPrivilege   = 0x1
	seGroupUseForDenyOnly = 0x10
	seGroupIntegrity      = 0x20
	seGroupLogonID        = 0xC0000000
	sePrivilegeEnabled    = 0x2
	aclRevision           = 2
	genericAll            = 0x10000000
	tokenAdjustPrivileges = 0x20
	tokenAdjustDefault    = 0x80

	// Well-known SIDs.
	sidEveryone      = "S-1-1-0"
	sidUsers         = "S-1-5-32-545"
	sidInteractive   = "S-1-5-4"
	sidAuthenticated = "S-1-5-11"
	sidRestricted    = "S-1-5-12"
	sidSystem        = "S-1-5-18"
	sidLowIL         = "S-1-16-4096"
	sidUntrustedIL   = "S-1-16-0"
	ilLow            = 0x1000

	// Job objects.
	jobBasicUIRestrictions  = 4
	jobExtendedLimitInfo    = 9
	jobLimitActiveProcess   = 0x8
	jobLimitProcessMemory   = 0x100
	jobLimitDieOnException  = 0x400
	jobLimitKillOnJobClose  = 0x2000
	jobUILimitAll           = 0xFF // handles, clipboard read/write, system parameters, display settings, global atoms, desktop, exit windows
	jobProcessMemoryLimit64 = 4 << 30
	jobProcessMemoryLimit32 = 1536 << 20

	// Processes and sections.
	processTerminate         = 0x1
	processSetQuota          = 0x100
	processSuspendResume     = 0x800
	processQueryLimited      = 0x1000
	processVMRead            = 0x10
	synchronize              = 0x100000
	createSuspended          = 0x4
	detachedProcess          = 0x8
	sectionQuery             = 0x1
	sectionMapWrite          = 0x2
	sectionMapRead           = 0x4
	secCommit                = 0x8000000
	secImage                 = 0x1000000
	secFile                  = 0x800000
	semFailCriticalErrors    = 0x1
	semNoGPFaultErrorBox     = 0x2
	semNoOpenFileErrorBox    = 0x8000
	errorNotAllAssigned      = 1300
	errorAccessDenied        = 5
	statusSuccess            = 0
	fileTypePipe             = 3
	appContainerName         = "ombrine.mediahelper"
	maxTokenInfo             = 64 << 10
	mitigationDynamicCode    = 2
	mitigationStrictHandle   = 3
	mitigationSyscallDisable = 4
	mitigationExtensionPoint = 6
	mitigationSignature      = 8
	mitigationFontDisable    = 9
	mitigationImageLoad      = 10
)

// ptrOf converts an address returned by the OS into a pointer (the
// vet-clean form of unsafe.Pointer(u) for memory Go does not manage).
func ptrOf(u uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&u)) }

// boolErr turns a BOOL result into an error.
func boolErr(r uintptr, e error) error {
	if r != 0 {
		return nil
	}
	if en, ok := e.(syscall.Errno); ok && en != 0 {
		return en
	}
	return syscall.EINVAL
}

func ntErr(r uintptr, what string) error {
	if r == statusSuccess {
		return nil
	}
	return fmt.Errorf("%s: NTSTATUS 0x%08x", what, uint32(r))
}

// tokenInfo reads a variable-size token information class.
func tokenInfo(t syscall.Token, class uint32) ([]byte, error) {
	n := uint32(256)
	for {
		if n > maxTokenInfo {
			return nil, errors.New("helper: token information too large")
		}
		b := make([]uint64, (n+7)/8) // 8-aligned
		buf := unsafe.Slice((*byte)(unsafe.Pointer(&b[0])), len(b)*8)
		err := syscall.GetTokenInformation(t, class, &buf[0], uint32(len(buf)), &n)
		if err == nil {
			return buf, nil
		}
		if err != syscall.ERROR_INSUFFICIENT_BUFFER {
			return nil, err
		}
	}
}

// tokenGroupsHdr is TOKEN_GROUPS.
type tokenGroupsHdr struct {
	GroupCount uint32
	Groups     [1]syscall.SIDAndAttributes
}

// groups lists a TOKEN_GROUPS buffer (tokenGroups, tokenRestrictedSids).
func groups(buf []byte) []syscall.SIDAndAttributes {
	tg := (*tokenGroupsHdr)(unsafe.Pointer(&buf[0]))
	n := int(tg.GroupCount)
	max := (len(buf) - int(unsafe.Offsetof(tg.Groups))) / int(unsafe.Sizeof(tg.Groups[0]))
	if n > max {
		n = max
	}
	if n <= 0 {
		return nil
	}
	return unsafe.Slice(&tg.Groups[0], n)
}

func mustSid(s string) *syscall.SID {
	sid, err := syscall.StringToSid(s)
	if err != nil {
		panic("helper: bad SID " + s)
	}
	return sid
}

func sidString(s *syscall.SID) string {
	str, err := s.String()
	if err != nil {
		return ""
	}
	return str
}

// tokenSpec chooses the helper's token.
type tokenSpec struct {
	restricting bool // restricting SIDs (Users, Everyone, logon, optionally RESTRICTED): no access to objects that grant only the user
	restricted  bool // RESTRICTED among the restricting SIDs (HKCU grants it read access)
	lowbox      bool // AppContainer (lowbox) token without capabilities: no network, only ALL APPLICATION PACKAGES objects
	desktop     bool // grant the helper access to the browser's window station and desktop (user32, D3D11)
}

// specFor maps a sandbox mode (and a test variant) to a token. ModeFull:
// AppContainer built from the restricted token; ModeLandlockOnly (the
// reduced mode): the restricted token at low integrity.
func specFor(m Mode, variant string) (tokenSpec, error) {
	switch variant {
	case "":
		if m == ModeFull {
			return tokenSpec{restricting: true, lowbox: true}, nil
		}
		return tokenSpec{restricting: true}, nil
	case "ac": // AppContainer from a token without restricting SIDs
		return tokenSpec{lowbox: true}, nil
	case "acr":
		return tokenSpec{restricting: true, lowbox: true}, nil
	case "acrR": // with RESTRICTED among the restricting SIDs
		return tokenSpec{restricting: true, restricted: true, lowbox: true}, nil
	case "acrd": // with window station and desktop access
		return tokenSpec{restricting: true, lowbox: true, desktop: true}, nil
	case "r":
		return tokenSpec{restricting: true}, nil
	case "rd":
		return tokenSpec{restricting: true, desktop: true}, nil
	case "lowil": // only privileges removed, groups deny-only, low integrity
		return tokenSpec{}, nil
	}
	return tokenSpec{}, fmt.Errorf("helper: unknown token variant %q", variant)
}

// helperToken builds the helper's primary token from the browser's:
// every privilege but SeChangeNotifyPrivilege deleted, every group but
// Everyone, Users, Interactive, Authenticated Users and the logon SID
// deny-only, low integrity, optionally restricting SIDs and an
// AppContainer package SID. The default DACL grants the user, SYSTEM,
// RESTRICTED, the logon SID (and the package SID) so that the helper can
// still open the objects it creates.
func helperToken(spec tokenSpec) (syscall.Token, string, error) {
	var self syscall.Token
	// MAXIMUM_ALLOWED: the restricted token's handle inherits this
	// handle's rights, and setTokenObjectSecurity needs WRITE_DAC and
	// WRITE_OWNER on it.
	if err := syscall.OpenProcessToken(currentProcess(), 0x02000000, &self); err != nil {
		return 0, "", fmt.Errorf("OpenProcessToken: %w", err)
	}
	defer self.Close()
	gbuf, err := tokenInfo(self, tokenGroups)
	if err != nil {
		return 0, "", fmt.Errorf("token groups: %w", err)
	}
	keep := map[string]bool{sidEveryone: true, sidUsers: true, sidInteractive: true, sidAuthenticated: true}
	var deny []syscall.SIDAndAttributes
	var logon *syscall.SID
	for _, g := range groups(gbuf) {
		switch {
		case g.Attributes&seGroupIntegrity != 0:
		case g.Attributes&seGroupLogonID == seGroupLogonID:
			logon = g.Sid
		case g.Attributes&seGroupUseForDenyOnly != 0:
		case keep[sidString(g.Sid)]:
		default:
			deny = append(deny, syscall.SIDAndAttributes{Sid: g.Sid})
		}
	}
	var restrict []syscall.SIDAndAttributes
	if spec.restricting {
		for _, s := range []string{sidUsers, sidEveryone} {
			restrict = append(restrict, syscall.SIDAndAttributes{Sid: mustSid(s)})
		}
		if spec.restricted {
			restrict = append(restrict, syscall.SIDAndAttributes{Sid: mustSid(sidRestricted)})
		}
		if logon != nil {
			restrict = append(restrict, syscall.SIDAndAttributes{Sid: logon})
		}
	}
	// The arrays' addresses are converted in the call expression (nil when
	// empty), so that LazyProc.Call's uintptrescapes keeps them on the
	// heap and alive for the call.
	var rt syscall.Token
	r, _, e := procCreateRestrictedToken.Call(uintptr(self), disableMaxPrivilege,
		uintptr(len(deny)), uintptr(unsafe.Pointer(unsafe.SliceData(deny))),
		0, 0, uintptr(len(restrict)), uintptr(unsafe.Pointer(unsafe.SliceData(restrict))),
		uintptr(unsafe.Pointer(&rt)))
	if err := boolErr(r, e); err != nil {
		return 0, "", fmt.Errorf("CreateRestrictedToken: %w", err)
	}
	desc := []string{"changenotifyonly", "denyonly"}
	if spec.restricting {
		desc = append(desc, "restricted")
	}
	if err := setIntegrity(rt, sidLowIL); err != nil {
		rt.Close()
		return 0, "", fmt.Errorf("low integrity: %w", err)
	}
	desc = append(desc, "lowil")
	user, err := self.GetTokenUser()
	if err != nil {
		rt.Close()
		return 0, "", err
	}
	dacl := []*syscall.SID{user.User.Sid, mustSid(sidSystem), mustSid(sidRestricted)}
	if logon != nil {
		dacl = append(dacl, logon)
	}
	final := rt
	var grant []*syscall.SID
	if logon != nil {
		grant = append(grant, logon)
	}
	if spec.lowbox {
		pkg, err := packageSid()
		if err != nil {
			rt.Close()
			return 0, "", err
		}
		lb, err := lowboxToken(rt, pkg)
		rt.Close()
		if err != nil {
			return 0, "", err
		}
		final = lb
		dacl = append(dacl, pkg)
		grant = append(grant, pkg)
		desc = append(desc, "appcontainer")
	}
	if spec.desktop {
		if err := grantDesktop(grant); err != nil {
			final.Close()
			return 0, "", fmt.Errorf("desktop access: %w", err)
		}
		desc = append(desc, "desktop")
	}
	if err := setDefaultDacl(final, dacl); err != nil {
		final.Close()
		return 0, "", fmt.Errorf("default DACL: %w", err)
	}
	if err := setTokenObjectSecurity(final, dacl[:2], dacl[2:]); err != nil {
		final.Close()
		return 0, "", fmt.Errorf("token object security: %w", err)
	}
	return final, strings.Join(desc, "+"), nil
}

func currentProcess() syscall.Handle {
	h, _ := syscall.GetCurrentProcess()
	return h
}

// tokenMandatoryLabel is TOKEN_MANDATORY_LABEL.
type tokenMandatoryLabel struct {
	Label syscall.SIDAndAttributes
}

func setIntegrity(t syscall.Token, sid string) error {
	s := mustSid(sid)
	tml := tokenMandatoryLabel{Label: syscall.SIDAndAttributes{Sid: s, Attributes: seGroupIntegrity}}
	size := unsafe.Sizeof(tml) + uintptr(syscall.GetLengthSid(s))
	r, _, e := procSetTokenInformation.Call(uintptr(t), tokenIntegrityLevel, uintptr(unsafe.Pointer(&tml)), size)
	return boolErr(r, e)
}

// newACL builds an ACL with one access-allowed ACE per SID (masks[i]
// for sids[i]).
func newACL(sids []*syscall.SID, masks []uint32) ([]uint64, error) {
	n := 8
	for _, s := range sids {
		n += 8 + int(syscall.GetLengthSid(s))
	}
	acl := make([]uint64, (n+7)/8)
	r, _, e := procInitializeAcl.Call(uintptr(unsafe.Pointer(&acl[0])), uintptr(len(acl)*8), aclRevision)
	if err := boolErr(r, e); err != nil {
		return nil, err
	}
	for i, s := range sids {
		r, _, e := procAddAccessAllowedAce.Call(uintptr(unsafe.Pointer(&acl[0])), aclRevision, uintptr(masks[i]), uintptr(unsafe.Pointer(s)))
		if err := boolErr(r, e); err != nil {
			return nil, err
		}
	}
	return acl, nil
}

// tokenDefaultDACL is TOKEN_DEFAULT_DACL.
type tokenDefaultDACL struct {
	dacl unsafe.Pointer // *ACL
}

// setDefaultDacl gives the token a default DACL granting GENERIC_ALL to
// each SID.
func setDefaultDacl(t syscall.Token, sids []*syscall.SID) error {
	masks := make([]uint32, len(sids))
	for i := range masks {
		masks[i] = genericAll
	}
	acl, err := newACL(sids, masks)
	if err != nil {
		return err
	}
	// TOKEN_DEFAULT_DACL holds a typed pointer, so that the GC sees (and
	// keeps alive) the ACL it refers to; td itself is kept alive by the
	// call's uintptrescapes.
	td := &tokenDefaultDACL{dacl: unsafe.Pointer(&acl[0])}
	r, _, e := procSetTokenInformation.Call(uintptr(t), tokenDefaultDacl, uintptr(unsafe.Pointer(td)), unsafe.Sizeof(*td))
	runtime.KeepAlive(acl)
	return boolErr(r, e)
}

// setTokenObjectSecurity lets the helper open its own token to lower it
// further (drop to untrusted integrity): the
// token object's DACL grants full access to owners and query/adjust
// rights to the helper's restricting and package SIDs, and its mandatory
// label is low so that a low-integrity helper may adjust it.
func setTokenObjectSecurity(t syscall.Token, owners, helper []*syscall.SID) error {
	const selfAccess = 0x8 | 0x10 | 0x20 | 0x80 | 0x20000 // query, query source, adjust privileges, adjust default, READ_CONTROL
	sids := append(append([]*syscall.SID(nil), owners...), helper...)
	masks := make([]uint32, len(sids))
	for i := range masks {
		masks[i] = genericAll
		if i >= len(owners) {
			masks[i] = selfAccess
		}
	}
	dacl, err := newACL(sids, masks)
	if err != nil {
		return err
	}
	low := mustSid(sidLowIL)
	n := 8 + 8 + int(syscall.GetLengthSid(low))
	// The SACL's address is converted in each call expression: a saved
	// integer would go stale if the (possibly stack-allocated) buffer
	// moved with stack growth between the calls.
	sacl := make([]uint64, (n+7)/8)
	r, _, e := procInitializeAcl.Call(uintptr(unsafe.Pointer(&sacl[0])), uintptr(len(sacl)*8), aclRevision)
	if err := boolErr(r, e); err != nil {
		return err
	}
	r, _, e = procAddMandatoryAce.Call(uintptr(unsafe.Pointer(&sacl[0])), aclRevision, 0, 1 /* NO_WRITE_UP */, uintptr(unsafe.Pointer(low)))
	if err := boolErr(r, e); err != nil {
		return fmt.Errorf("AddMandatoryAce: %w", err)
	}
	const seKernelObject, daclInfo, labelInfo = 6, 0x4, 0x10
	r, _, _ = procSetSecurityInfo.Call(uintptr(t), seKernelObject, daclInfo|labelInfo, 0, 0,
		uintptr(unsafe.Pointer(&dacl[0])), uintptr(unsafe.Pointer(&sacl[0])))
	if r != 0 {
		return fmt.Errorf("SetSecurityInfo: %w", syscall.Errno(r))
	}
	return nil
}

// packageSid derives the AppContainer SID of the helper (no profile is
// created: the lowbox token needs only the SID).
func packageSid() (*syscall.SID, error) {
	if err := procDeriveAppContainerSid.Find(); err != nil {
		return nil, err
	}
	name, _ := syscall.UTF16PtrFromString(appContainerName)
	var p uintptr
	r, _, _ := procDeriveAppContainerSid.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&p)))
	if int32(r) < 0 || p == 0 {
		return nil, fmt.Errorf("DeriveAppContainerSidFromAppContainerName: HRESULT 0x%08x", uint32(r))
	}
	defer procFreeSid.Call(p)
	return (*syscall.SID)(ptrOf(p)).Copy()
}

// objectAttributes is OBJECT_ATTRIBUTES.
type objectAttributes struct {
	Length     uint32
	RootDir    uintptr
	ObjectName uintptr
	Attributes uint32
	SecDesc    uintptr
	SecQoS     uintptr
}

// lowboxToken turns t into an AppContainer token without capabilities.
func lowboxToken(t syscall.Token, pkg *syscall.SID) (syscall.Token, error) {
	if err := procNtCreateLowBoxToken.Find(); err != nil {
		return 0, err
	}
	oa := objectAttributes{}
	oa.Length = uint32(unsafe.Sizeof(oa))
	var out syscall.Token
	r, _, _ := procNtCreateLowBoxToken.Call(uintptr(unsafe.Pointer(&out)), uintptr(t), 0xF01FF, /* TOKEN_ALL_ACCESS */
		uintptr(unsafe.Pointer(&oa)), uintptr(unsafe.Pointer(pkg)), 0, 0, 0, 0)
	if err := ntErr(r, "NtCreateLowBoxToken"); err != nil {
		return 0, err
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// Job objects.

// jobLimits is the part of JOBOBJECT_EXTENDED_LIMIT_INFORMATION the
// helper sets and checks; encoded by hand because the C layout (8-byte
// LARGE_INTEGER alignment) differs from Go's on 386.
type jobLimits struct {
	flags         uint32
	activeProcess uint32
	processMemory uint64
}

func ptrSize() int { return int(unsafe.Sizeof(uintptr(0))) }

// jobExtSize is sizeof(JOBOBJECT_EXTENDED_LIMIT_INFORMATION): 144 on 64-bit, 112 on 32-bit.
func jobExtSize() int {
	if ptrSize() == 8 {
		return 144
	}
	return 112
}

func putUintptr(b []byte, off int, v uint64) {
	if ptrSize() == 8 {
		*(*uint64)(unsafe.Pointer(&b[off])) = v
	} else {
		*(*uint32)(unsafe.Pointer(&b[off])) = uint32(v)
	}
}

func getUintptr(b []byte, off int) uint64 {
	if ptrSize() == 8 {
		return *(*uint64)(unsafe.Pointer(&b[off]))
	}
	return uint64(*(*uint32)(unsafe.Pointer(&b[off])))
}

// Offsets inside JOBOBJECT_EXTENDED_LIMIT_INFORMATION.
func jobOffsets() (flags, active, procMem int) {
	if ptrSize() == 8 {
		return 16, 40, 112
	}
	return 16, 28, 96
}

func encodeJobLimits(l jobLimits) []uint64 {
	buf := make([]uint64, jobExtSize()/8)
	b := unsafe.Slice((*byte)(unsafe.Pointer(&buf[0])), jobExtSize())
	fo, ao, mo := jobOffsets()
	*(*uint32)(unsafe.Pointer(&b[fo])) = l.flags
	*(*uint32)(unsafe.Pointer(&b[ao])) = l.activeProcess
	putUintptr(b, mo, l.processMemory)
	return buf
}

func decodeJobLimits(buf []uint64) jobLimits {
	b := unsafe.Slice((*byte)(unsafe.Pointer(&buf[0])), jobExtSize())
	fo, ao, mo := jobOffsets()
	return jobLimits{flags: *(*uint32)(unsafe.Pointer(&b[fo])), activeProcess: *(*uint32)(unsafe.Pointer(&b[ao])),
		processMemory: getUintptr(b, mo)}
}

// wantJob is the helper job: the helper dies with the browser's last job
// handle, cannot create processes, cannot show crash dialogs and has a
// memory ceiling; UI restrictions confine it away from the desktop.
func wantJob() jobLimits {
	mem := uint64(jobProcessMemoryLimit64)
	if ptrSize() == 4 {
		mem = jobProcessMemoryLimit32
	}
	return jobLimits{flags: jobLimitKillOnJobClose | jobLimitActiveProcess | jobLimitDieOnException | jobLimitProcessMemory,
		activeProcess: 1, processMemory: mem}
}

// newJob creates an unnamed job object with the helper limits.
func newJob(uiLimits uint32) (syscall.Handle, error) {
	r, _, e := procCreateJobObjectW.Call(0, 0)
	if r == 0 {
		return 0, fmt.Errorf("CreateJobObject: %w", boolErr(r, e))
	}
	job := syscall.Handle(r)
	lim := encodeJobLimits(wantJob())
	r, _, e = procSetInformationJobObject.Call(uintptr(job), jobExtendedLimitInfo, uintptr(unsafe.Pointer(&lim[0])), uintptr(jobExtSize()))
	if err := boolErr(r, e); err != nil {
		syscall.CloseHandle(job)
		return 0, fmt.Errorf("job limits: %w", err)
	}
	ui := uiLimits
	r, _, e = procSetInformationJobObject.Call(uintptr(job), jobBasicUIRestrictions, uintptr(unsafe.Pointer(&ui)), 4)
	if err := boolErr(r, e); err != nil {
		syscall.CloseHandle(job)
		return 0, fmt.Errorf("job UI restrictions: %w", err)
	}
	return job, nil
}

// ownJob reads the limits of the job this process belongs to (its
// immediate job if nested); ok false: not in a job.
func ownJob() (jobLimits, uint32, bool) {
	var in int32
	r, _, _ := procIsProcessInJob.Call(uintptr(currentProcess()), 0, uintptr(unsafe.Pointer(&in)))
	if r == 0 || in == 0 {
		return jobLimits{}, 0, false
	}
	buf := make([]uint64, jobExtSize()/8)
	r, _, _ = procQueryInformationJobObject.Call(0, jobExtendedLimitInfo, uintptr(unsafe.Pointer(&buf[0])), uintptr(jobExtSize()), 0)
	if r == 0 {
		return jobLimits{}, 0, false
	}
	var ui uint32
	r, _, _ = procQueryInformationJobObject.Call(0, jobBasicUIRestrictions, uintptr(unsafe.Pointer(&ui)), 4, 0)
	if r == 0 {
		return jobLimits{}, 0, false
	}
	return decodeJobLimits(buf), ui, true
}

// ---------------------------------------------------------------------------
// Sections.

// newSection creates a pagefile-backed section of size bytes, committed
// at creation (the helper can never make the browser's view fault), and
// maps it read/write.
func newSection(size int64) (syscall.Handle, []byte, error) {
	h, err := syscall.CreateFileMapping(syscall.InvalidHandle, nil, syscall.PAGE_READWRITE|secCommit,
		uint32(uint64(size)>>32), uint32(size), nil)
	if err != nil {
		return 0, nil, fmt.Errorf("CreateFileMapping: %w", err)
	}
	view, err := mapSection(h, size)
	if err != nil {
		syscall.CloseHandle(h)
		return 0, nil, err
	}
	return h, view, nil
}

func mapSection(h syscall.Handle, size int64) ([]byte, error) {
	addr, err := syscall.MapViewOfFile(h, syscall.FILE_MAP_READ|syscall.FILE_MAP_WRITE, 0, 0, uintptr(size))
	if addr == 0 {
		return nil, fmt.Errorf("MapViewOfFile: %w", err)
	}
	return unsafe.Slice((*byte)(ptrOf(addr)), int(size)), nil
}

func unmapSection(b []byte) {
	if len(b) > 0 {
		syscall.UnmapViewOfFile(uintptr(unsafe.Pointer(&b[0])))
	}
}

// sectionBasicInfo is SECTION_BASIC_INFORMATION.
type sectionBasicInfo struct {
	Base       uintptr
	Attributes uint32
	Size       int64
}

// sectionSize returns the size of a pagefile-backed section (ok false for
// anything else: not a section, an image or file mapping, no query
// access).
func sectionSize(h syscall.Handle) (int64, bool) {
	var info sectionBasicInfo
	var ret uintptr
	r, _, _ := procNtQuerySection.Call(uintptr(h), 0 /* SectionBasicInformation */, uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info), uintptr(unsafe.Pointer(&ret)))
	if r != statusSuccess || info.Attributes&(secImage|secFile) != 0 || info.Attributes&secCommit == 0 {
		return 0, false
	}
	return info.Size, true
}

// dupInheritable returns an inheritable duplicate of h with the given
// access (0: the same access).
func dupInheritable(h syscall.Handle, access uint32) (syscall.Handle, error) {
	p := currentProcess()
	var out syscall.Handle
	opt := uint32(0)
	if access == 0 {
		opt = syscall.DUPLICATE_SAME_ACCESS
	}
	if err := syscall.DuplicateHandle(p, h, p, &out, access, true, opt); err != nil {
		return 0, err
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// The helper's view of itself.

// selfToken describes the token this process runs with.
type selfToken struct {
	appContainer bool
	restricted   bool
	integrity    uint32 // RID of the mandatory label
	privileges   int    // privileges present (enabled or not)
}

func querySelfToken() (selfToken, error) {
	var st selfToken
	t := syscall.Token(^uintptr(3)) // GetCurrentProcessToken(): query-only pseudo handle
	if b, err := tokenInfo(t, tokenIsAppContainer); err == nil && len(b) >= 4 {
		st.appContainer = *(*uint32)(unsafe.Pointer(&b[0])) != 0
	}
	if b, err := tokenInfo(t, tokenRestrictedSids); err == nil {
		st.restricted = len(groups(b)) > 0
	}
	b, err := tokenInfo(t, tokenIntegrityLevel)
	if err != nil {
		return st, err
	}
	tml := (*tokenMandatoryLabel)(unsafe.Pointer(&b[0]))
	if tml.Label.Sid == nil {
		return st, errors.New("no integrity label")
	}
	s := sidString(tml.Label.Sid)
	i := strings.LastIndexByte(s, '-')
	var rid uint32
	if _, err := fmt.Sscanf(s[i+1:], "%d", &rid); err != nil || !strings.HasPrefix(s, "S-1-16-") {
		return st, errors.New("bad integrity label " + s)
	}
	st.integrity = rid
	if b, err := tokenInfo(t, tokenPrivileges); err == nil && len(b) >= 4 {
		st.privileges = int(*(*uint32)(unsafe.Pointer(&b[0])))
	}
	return st, nil
}

// lowerIntegrity sets this process's token to the untrusted level.
func lowerIntegrity() error {
	var t syscall.Token
	if err := syscall.OpenProcessToken(currentProcess(), syscall.TOKEN_QUERY|tokenAdjustDefault, &t); err != nil {
		return err
	}
	defer t.Close()
	return setIntegrity(t, sidUntrustedIL)
}

// mitigate enables one process mitigation policy (a DWORD of flags).
func mitigate(policy, flags uint32) error {
	if err := procSetProcessMitigationPolicy.Find(); err != nil {
		return err
	}
	v := flags
	r, _, e := procSetProcessMitigationPolicy.Call(uintptr(policy), uintptr(unsafe.Pointer(&v)), 4)
	return boolErr(r, e)
}

// mono is a system-wide monotonic clock in nanoseconds (shared by the
// browser and its helpers for start-up timing).
func mono() int64 {
	var c, f int64
	procQueryPerformanceCounter.Call(uintptr(unsafe.Pointer(&c)))
	procQueryPerformanceFrequency.Call(uintptr(unsafe.Pointer(&f)))
	if f <= 0 {
		return 0
	}
	return c/f*1e9 + c%f*1e9/f
}
