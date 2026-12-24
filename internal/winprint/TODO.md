# internal/winprint TODO

Windows spooler printing through GDI (syscall, no cgo): printer list and
capabilities from DeviceCapabilitiesW, job options in the driver DEVMODEW,
pages rendered by internal/printraster and drawn with StretchDIBits in
bands, mapped 1:1 onto the physical paper.

Not done / to verify:
- VM verification on Windows 10/11 (the VMs were busy): list printers
  (local, network connections, "Microsoft Print to PDF", "Microsoft XPS
  Document Writer", an IPP Class Driver queue), print to "Microsoft Print
  to PDF" (it shows a save dialog: needs the output path through
  DOCINFOW.lpszOutput to run unattended) and check page placement, paper,
  orientation, duplex/colour/copies fields, cancellation (AbortDoc), and a
  slow network queue against the 5 s dialog timeout. Only cross-compiled
  and unit-tested so far (plus a smoke test under wine, see below).
- DLLs load through syscall.NewLazyDLL like the rest of the tree
  (x/sys/windows' NewLazySystemDLL is not available); consider loading
  winspool.drv/gdi32.dll by full system32 path.
- Raster only. A vector path (XPS through the Print Document Package API,
  or EMF) would give smaller jobs and sharper text on 1200 dpi devices;
  render resolution is capped at 600 dpi.
- A landscape page on a driver that ignored dmOrientation is turned onto
  the portrait paper (printraster Portrait); check the rotation direction
  against duplex short-edge binding on a real device.
- Copies the driver cannot make are produced by re-rendering the document
  per copy (collated) or repeating pages (uncollated).
- No job status / queue monitoring after EndDoc; no "Print using system
  dialog" (PrintDlgEx) and no driver property sheet (DocumentPropertiesW
  with DM_IN_PROMPT).
- Forms beyond DC_PAPERS (EnumForms) and media types (DC_MEDIATYPES) are
  not offered; custom sizes use DMPAPER_USER with dmPaperWidth/Length.
