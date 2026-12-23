// Package download implements file downloads: naming (RFC 6266
// Content-Disposition parsing, Chromium-compatible file name generation and
// sanitization, unique names), dangerous file type classification, the
// platform Downloads folder, the download manager and download history.
//
// Everything that derives a name from a response treats the input as hostile:
// header and name sizes are capped, all loops are bounded, and generated
// names are safe as a single path component on Linux, macOS and Windows.
package download
