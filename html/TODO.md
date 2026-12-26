# html — known gaps, deliberate drops, and notes

## Status
- Tokenizer: all WHATWG states, including the 2025+ processing-instruction
  states. The named character reference table is complete (2231 entries,
  generated from entities.json).
- Tree builder: all insertion modes, including the new "customizable select"
  rules (select/option/optgroup handled in "in body", plus selectedcontent
  cloning). Also covered: adoption agency, Noah's Ark, foster parenting,
  templates, foreign content, quirks/limited-quirks detection, noscript per
  scripting flag, and fragment parsing.
- html5lib/WPT tree-construction (WPT copy, Dec 2026, 1870 tests / 3904 runs
  with both scripting modes): 3902/3904 in spec-compatible mode. The only
  failure is tests1.dat:1129, a 1041-byte attribute name dropped by
  `Limits.MaxAttrNameLen` (1 KiB).
- html5lib tokenizer tests: 7042/7042 in the default (spec) mode. 4 tests are skipped because their input contains
  lone surrogates, which Go strings can't represent.

## Deliberate drops (policy: drop pathological input)
All of these are configurable through `ParseOptions.Limits`:
- Control characters and noncharacters are kept, as the spec says (parse
  errors only); NUL becomes U+FFFD or is dropped. They used to be stripped
  before tokenising, which turned `<scr\x01ipt>` into a live script and
  `one\x01rror=` into an event handler (markup a sanitizer rightly treats as
  inert), and put the parser out of step with the preload scanner. The old
  policy remains as the opt-in `ParseOptions.StripControlChars` (no engine
  caller); text rendering ignores the characters (gfx/text shaping).
- Open-element depth limit is 512. Deeper start tags are ignored (their
  text goes to the deepest allowed element). Raw-text elements (script,
  style, textarea, title, ...) are always inserted, so the tokenizer state
  stays consistent.
- Default limits: 1024 attributes per element, 1 KiB attribute names, 1 MiB
  attribute values, and 256-byte tag names. Longer tags are dropped
  entirely. Comments are capped at 1 MiB and doctypes at 1 KiB. Building
  stops after 2M nodes. Input is capped at 64 MiB.
- `<plaintext>` keeps the spec's PLAINTEXT tokenizer state (raw text to
  EOF), which is effectively `<pre>` with raw text.
- `<isindex>` is no longer special in the spec, and it isn't special here
  either. `<image>` → `<img>` is kept, since sites depend on it.

## Not implemented
- Template `for` patching and template content namespaces are ignored.
  (Declarative shadow DOM is implemented: the document parser and
  `SetHTMLUnsafe`/`ParseHTMLUnsafe` attach shadow roots; `innerHTML` and
  `ParseFragment` keep `<template shadowrootmode>` as a plain template.)
- Encoding sniffing/decoding is netload's job: input must be UTF-8. Invalid
  UTF-8 becomes U+FFFD. `<meta charset>` reparsing isn't supported.
- Speculative parsing / preload scanner.
- document.write: `Parser.DocumentWrite` inserts at the insertion point and
  tokenizes reentrantly while a script runs from `OnScript`. Nesting is
  bounded at 32 levels; deeper writes are tokenized later by the outer
  loop. Async/deferred scripts and "pending parsing-blocking script" are
  engine concerns. The parser only calls `OnScript` synchronously at
  `</script>`. An implied `document.open()` (writing after parsing
  finishes) isn't supported: `DocumentWrite` returns false.
- Parse errors are reported through `OnError` with codes for the common
  cases. Not every spec error code is emitted, and the html5lib `#errors`
  sections aren't checked.
- `Parser.Stop()` aborts parsing. There is no "aborted" readyState handling
  beyond that.

## Testing
- `go test ./html/` runs the embedded cases (testdata/tree/*.dat,
  testdata/tokenizer/*.test), robustness/limit tests, chunked-input
  equivalence tests, document.write tests and fuzz seeds.
- External suites:
  `HTML5LIB_TREE=<dir with *.dat> HTML5LIB_TOKENIZER=<html5lib tokenizer dir> go test ./html/ -run HTML5Lib -v`
  (with `HTML5LIB_FAILURES=<file>`, failures are written for inspection).
  scripted_*.dat tests run with a tiny fake script runner in script_test.go.
- Fuzz: `go test ./html/ -run XXX -fuzz FuzzParse` / `-fuzz FuzzParseFragment`.

## Site-compat findings

- **FIXED** (tokenizer.go sAttrValueDQ/SQ now suspends instead of emitting EOF when the fast loop exhausts buffered input; TestWriteSplitAnywhere checks every split point). Was: **Content lost when a `Write` chunk ends inside a quoted attribute value.**
  Repro (see `engine/parsechunk_test.go` TestParseSplitAttribute):
  ```go
  p := html.NewParser(html.ParseOptions{Document: doc})
  p.Write(`<!DOCTYPE html><body><p><a href="abc`)
  p.Write(`" title="x">t</a></p><p id=after>after</p>`)
  p.Close()
  // doc.GetElementByID("after") == nil: the <a> and everything after it are gone
  ```
  Seen on en.wikipedia.org/wiki/Alan_Turing: the 64 KiB parse chunk boundary
  falls inside an `href`, and the article body disappears. The engine now
  ends its chunks after a `>` (`engine/doc.go` chunkEnd). document.write
  chunks and other callers are still affected.

## Request from engine (dfmisc-js, 2026-12-24): pause on a written script

- A parser-blocking script (external, classic, no async/defer) that
  `document.write` inserts from a running script must pause the parser:
  HTML tree construction, script end tag, "if the parser's script nesting
  level is not zero, set the parser pause flag ... and abort the
  processing of any nested invocations of the tokenizer". The written
  script then runs after the writing script returned (at the top level,
  so its microtasks see it as `document.currentScript`), and markup
  written after it is parsed only after it ran. Today `DocumentWrite`
  tokenizes to its end and the engine runs the script inside the write
  call (OnScript, engine/scripts.go prepareScript). Needed: a way for
  OnScript to pause a nested `DocumentWrite` run (stop after the end tag;
  later writes only insert input) and to resume it, so the engine can
  run the pending script when the outer OnScript returns. Oracle case:
  testdata/oracle/js/document-write-external-script (known_failure).

## Request (docs/security-status.md top 9, from the interruptibility work)

- Fragment/document parsing driven by script (innerHTML/outerHTML setters,
  insertAdjacentHTML, DOMParser, document.write) cannot be interrupted:
  `'<div class=a><span>x</span><b>y</b></div>'.repeat(4e5)` as innerHTML
  takes ~4.5 s in one call, and the cost grows with the string (up to the
  JS max string length). Please poll `dom.Document.InterruptHook` through a
  `dom.Poller` (dom/interrupt.go) every N tokens/nodes in the tree builder
  and stop early (the partially built fragment is still a valid tree; the
  webapi binding then terminates the script).

## Throughput (perf round, 2026-12-23)
Done: input preprocessed straight into the rune buffer (no intermediate
slice, ASCII runs copied in a tight loop); token text, tag/attribute name
and value buffers are reusable byte buffers (sbuf.go) instead of
strings.Builder; tag and attribute names interned from a static table;
start-tag attribute lists reused across tokens (consumers copy); text
runs appended in bulk; named character references looked up without
allocating; the tree builder buffers a Text node's data only when a
second token coalesces into it (it used to copy every text, inline
scripts included). amazon.fr home 10.1 -> 5.9 ms, 21.8k -> 11.0k allocs;
search page 36.8 -> 26.9 ms, 246k -> 113k allocs (a lab host, GOMAXPROCS=4).
Left, measured: the rune buffer itself (4 bytes per input byte, zeroed:
~12% of the time on a 2.3 MB page) -> a byte-based tokenizer (L).
(done, 2026-12-25) Per-node dom insert no longer allocates `[]*Node{node}` when
no mutation observers are registered (`dom` `insertSingle`/`queueChildAdded`).

## Allocation (gcgap, 2026-12-23)

- Done: SerializeChildren (innerHTML) sizes its builder from a walk of
  the subtree (childrenSizeHint) instead of growing it by doubling
  (amazon.fr handlers read innerHTML of large subtrees: ~0.6 GB of
  builder growth per run).
- (done, 2026-12-25) `Serialize` (outerHTML) and `GetHTML` now pre-size their
  builders with size hints (`nodeSizeHint`, `childrenSizeHint`). The XML
  serializer still grows from empty.

## Script-free fix-up heuristics (html/jsoff.go)

- `wallPhrases` covers English, French, German, Spanish, Italian, Dutch,
  Portuguese and Polish "enable JavaScript" wording plus common robot-check
  texts; extend it when a wall in another language is reported.
- `FuzzLazyEdits` covers LazyEdits, HasNoscriptFallback, LazySettled and
  DetectShell on arbitrary markup.
