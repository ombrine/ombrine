# internal/brotli

Pure-Go Brotli (RFC 7932) decoder used by `netload` for the `br`
Content-Encoding.

This is a verbatim copy of `gfx/text/internal/brotli` (the WOFF2 decoder's
Brotli implementation, owned by gfx/text). Go `internal/` visibility rules
prevent netload from importing that package, so the code was duplicated
rather than moved while other agents own gfx/text.

**Streaming decoder (2026-12-23):** this copy also has `Reader` (reader.go), an
incremental decoder (bounded by the window plus 64 KiB, output cap) that netload
uses for streamed documents. To support it the bit reader in brotli.go gained a
streaming mode (`fill(need)`, `refill`, `takeAligned`, `pad`) and `huffman.decode`
retries with more input when a code is longer than the bits buffered; `Decode`
behaves as before. gfx/text's copy does not need these changes (WOFF2 decodes
whole buffers), so the two copies now differ in brotli.go too; consolidate onto
this one.

**Planned consolidation:** gfx/text should switch its import to
`browser/internal/brotli` and delete `gfx/text/internal/brotli`. Until then,
fixes to either copy must be applied to both (`diff -r` the two directories;
only this README and the package doc comment differ, plus the extra
known-answer/fuzz tests in this copy).

**Independent review (Neon), 2026-12-23:** no decoder defects found. Both copies now
reserve each meta-block's output up front (doubling capped at `maxSize`), so the total
allocated across reallocations stays under 2x the output instead of append's ~5x; this
was part of the WOFF2 size finding (see gfx/TODO.md).
