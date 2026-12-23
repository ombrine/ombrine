# internal/ipp TODO

Pure-Go IPP/1.1 client for the local CUPS server (printing phase 2).

Done: RFC 8010 encoding/decoding (bounded, fuzzed), HTTP over the CUPS unix
socket / localhost:631 / $CUPS_SERVER, CUPS-Get-Printers, CUPS-Get-Default,
Get-Printer-Attributes, Print-Job (application/pdf, octet-stream fallback),
Get-Job-Attributes, PWG media names.

Not done:
- Authentication: HTTP 401 and IPP not-authenticated/not-authorized return
  ErrAuthRequired. Basic (needs a password prompt in the UI), Negotiate
  (Kerberos) and CUPS local certificate auth (/run/cups/certs, root only)
  are not implemented.
- TLS (IPPS, HTTP Upgrade to TLS when cupsd has "Encryption Required"):
  reported as an error.
- Network printers without CUPS (IPP Everywhere via DNS-SD/mDNS discovery,
  ipp://printer:631/ipp/print directly): the client can talk to any IPP
  URL host, but there is no discovery.
- Cancel-Job, Get-Jobs (a job list in the UI), Create-Job/Send-Document
  (streaming large jobs), media-col (margins, media source).
- Windows (XPS Print API / GDI print spooler) and macOS (Cocoa
  NSPrintOperation via purego, or CUPS, which macOS also runs: this client
  may work there against /private/var/run/cupsd) backends are out of scope.
- Not tested against a real cupsd (none on the dev and lab machines): only
  against the in-process fake server and RFC example bytes.
