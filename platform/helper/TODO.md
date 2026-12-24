# platform/helper TODO

- Policy.Seccomp extras must appear in the syscall tables (sysnum.go, generated from the
  Go zsysnum tables plus kernel numbers for a fixed name list); extend the generator's list
  when a role needs a syscall outside it.
- ModeLandlockOnly: pathname unix-socket connects are not restricted by Landlock before
  LockDown (kernel Landlock has no such right below ABI 6), so a driver can reach e.g. the
  D-Bus system socket during its initialisation (seen: NVIDIA's libEGL). After LockDown
  socket() is denied. ModeFull has no /run at all.
- ARCHITECTURE.md (not ours): list platform/helper and the roles ("gpu": platform/gpu/helper;
  "media": the media helper) with the dispatcher rule (cmd/browser calls
  platform/gpu/helper.Main, i.e. RunIfHelper, first thing in main).

## macOS (Seatbelt helper, 2026-12-24)

- media/codec/video/hw/remote (not ours): client.go `sample()` moves every in-band SPS/PPS
  to the front of the access unit. A stream that redefines a PPS id between the fields of a
  paired-field AU (JVT CVPA1_TOSHIBA_B) then decodes with the wrong PPS (VT OSStatus -8969,
  3/90 frames; in-process 90/90). Keep in-band parameter sets in place and prepend only the
  resent ones. Platform-neutral.
- media/codec/video/hw (not ours): ProbeTimeout (300 ms) is close to the macOS media
  helper's start-up (about 110 ms on an M2, 145 ms on the Intel VM, plus the probe), so a
  page that asks for H.264 right after the browser starts may get "unsupported". Consider a
  longer wait for proxy backends, or re-answering support once the probe completes.
- On macOS a role runs from main only (dispatch_darwin.go); Spawn refuses until main has
  called IsInvocation. Binaries other than cmd/browser that link the media stack
  (cmd/rtcinterop, tools) therefore get no hardware codecs on macOS unless their main calls
  platform/helper.RunIfHelper first. mediahelper.go's package doc (not ours) still says the
  role is dispatched from init everywhere.
- ARCHITECTURE.md (not ours): the platform/helper row should mention macOS (Seatbelt via
  platform/darwin/seatbelt; SOCK_STREAM with length framing; POSIX shm sized once).

## Windows (AppContainer helper, 2026-12-24)
- Not ours: sandbox_test.go TestLandlockRules fails when the test binary runs on Windows (it builds
  paths with filepath and compares against slash paths). It is a portable file; skip it off Linux or
  use path instead of filepath.
- The interactive-session run (scheduled task /it, medium-integrity console user) and the SSH session
  (elevated admin, session 0) pass alike. DXVA (SpawnOptions.Desktop, on by default in the media role
  since 2026-12-24) only checked to the point of D3D11CreateDevice succeeding (the test VM has no video
  decode engine); needs a machine with a GPU. Process mitigations after user32 was loaded: win32k,
  nodyncode, signedonly, stricthandle and untrusted integrity all still apply on the VM. LockDown steps
  with a "?" suffix are best effort ("-step" in the sandbox description on failure).
- The reduced mode (ModeLandlockOnly: no AppContainer, BROWSER_HELPER_NO_APPCONTAINER=1) leaves the
  network reachable (loopback connect succeeds); only for systems where lowbox tokens fail.
- LPAC (less privileged AppContainer) needs the ALL_APPLICATION_PACKAGES_POLICY process attribute,
  which os.StartProcess cannot pass; would need our own CreateProcess with a STARTUPINFOEX. The helper
  gets no capabilities, so plain AppContainer already denies network and most objects.
- ARCHITECTURE.md (not ours): the platform/helper row should mention Windows (restricted token,
  AppContainer, job object; anonymous pipes with length framing; pagefile-backed section).
