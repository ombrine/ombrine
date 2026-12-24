// Package pdfread parses PDF files for the built-in PDF viewer, assuming
// every file is hostile.
//
// It owns the lexer and object model (Object, Dict, Stream, Ref), xref
// tables and streams, incremental updates, object streams, recovery of
// broken files by scanning for objects, the stream filters (Flate, LZW,
// ASCII85/Hex, RunLength, predictors; CCITT, JBIG2 and JPEG 2000 in the
// subpackages ccitt, jbig2 and jpx), the standard security handler (RC4,
// AES-128/256), the page tree, outlines, destinations, link annotations
// and the content stream tokenizer (NewContentParser). Actions such as
// JavaScript or Launch are never represented.
//
// Entry points: Open returns a Document (safe for concurrent use) with
// NumPages, Page, Outline, Annotations, ResolveDest and WriteUpdate (save
// as an incremental update, used by pdfform). Every costly step is charged
// to a Budget (operations, decoded bytes, pixels, fonts, deadline).
package pdfread
