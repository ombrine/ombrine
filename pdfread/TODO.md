# pdfread — TODO and known gaps

- Encryption: only the Standard security handler (RC4 40–128, AES-128,
  AES-256 R5/R6). Public-key (Adobe.PubSec) and other handlers report an
  error. Permissions (/P) are not enforced (the viewer only displays,
  prints and saves the original bytes, as other viewers do).
- Linearization hints are ignored and documents are parsed from a
  complete buffer: no progressive display of partially downloaded files.
- Object streams: /Extends chains are not followed for lookups (objects
  are found through the xref, which lists them anyway).
- Recovery rebuilds the xref by scanning "n g obj"; a document whose
  trailer and catalog are both lost is opened only if an object has
  /Type /Catalog.
- Filters: JPXDecode and DCTDecode are returned undecoded to the caller
  (DecodeImageData) for the image decoders; JBIG2 text regions with
  refinement and halftones are decoded by pdfread/jbig2 (see its doc).
- Fuzz targets: FuzzOpen, FuzzFilters, FuzzContent (fuzz_test.go).
- `Open`, the page tree, outline and annotation lookups run synchronously
  (the viewer calls them on the event loop) and take no Budget: their
  cost is bounded by the structural caps (object/xref stream bytes,
  outline items, name-tree entries), not by time or an interrupt. An
  `Options.Interrupt` plus running `open()` off the event loop behind the
  viewer's load blocker would close that (security review 3, PDF-1/PDF-5
  suggestion 4).
