# internal/ipp TODO

Pure-Go IPP/1.1 client: the local CUPS server (Linux, macOS) and
driverless IPP Everywhere devices (`Device`, found by internal/dnssd).

Done: RFC 8010 encoding/decoding (bounded, fuzzed), HTTP over the CUPS unix
socket (/run/cups/cups.sock, /var/run/cups/cups.sock, macOS
/private/var/run/cupsd) / localhost:631 / $CUPS_SERVER, CUPS-Get-Printers,
CUPS-Get-Default, Get-Printer-Attributes, Print-Job (application/pdf,
octet-stream fallback; streamed documents with a size cap), Get-Job-Attributes,
PWG media names; capabilities (caps.go: printer-uuid, collate, number-up,
print-quality, media-source, PWG Raster resolutions/types/sheet-back) and
the matching job attributes (media-col with media-source, number-up,
print-quality, multiple-document-handling); `Device` for ipp:// URIs at
private/link-local/loopback addresses only (URI check + dial check); PWG
Raster writer (pwg.go) with libcups' back-side transforms; ipptest fake
printer + PWG Raster reader. Fuzz: FuzzPrinterCaps, FuzzPWGRoundTrip,
FuzzDecodePWG besides the decoder targets.

Not done:
- Authentication: HTTP 401 and IPP not-authenticated/not-authorized return
  ErrAuthRequired. Basic (needs a password prompt in the UI), Negotiate
  (Kerberos) and CUPS local certificate auth (/run/cups/certs, root only)
  are not implemented.
- TLS: IPPS (_ipps._tcp, self-signed device certificates: trust on first
  use) and HTTP Upgrade to TLS when cupsd has "Encryption Required".
- Apple URF (image/urf) for AirPrint-only printers that take neither PDF
  nor PWG Raster (the UI skips them); PostScript-only printers.
- Cancel-Job, Get-Jobs (a job list in the UI), job progress/state after
  submission (the UI reports "Sent to" once Print-Job is accepted),
  Validate-Job before sending, Create-Job/Send-Document.
- media-col-database (per-media margins, borderless), media-type,
  finishings (staple, punch), output-bin.
- Verify against a real cupsd and a real IPP Everywhere printer (none on
  the dev and lab machines; only the in-process fakes and RFC bytes so
  far). macOS: check on a VM that /private/var/run/cupsd answers and that
  AirPrint queues list (VMs were busy; TODO).
