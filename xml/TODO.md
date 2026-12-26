# xml — known gaps and cross-package notes

## Not implemented / simplified
- No DTD validation. The internal subset is tokenized, and only its basic
  syntax is checked. `<!ELEMENT>`, `<!ATTLIST>` and `<!NOTATION>` are skipped.
- `<!ATTLIST>` defaults are not applied. This includes `#FIXED` `xmlns`
  defaults, so a document that relies on an ATTLIST to declare its namespace
  ends up with elements in no namespace. Expat (Firefox) applies these defaults
  from the internal subset.
- Attribute types from ATTLIST are ignored. Every attribute is treated as CDATA,
  so there is no extra normalization for tokenized types, and `ID`-typed
  attributes are not registered.
- (done, 2026-12-25) `Options.Abort`, `dom.Document.InterruptHook`, and the
  DOM budget are now polled periodically throughout XML parsing (not only
  after `OnScript`), and `webapi/parser.go` passes `InterruptHook` and discards
  aborted/failed XML documents from the DOM budget.
- External entities and the external DTD subset are never loaded. There is no
  I/O except reading the given reader.
  - A reference to an external parsed entity in content is dropped silently.
  - The same reference in an attribute value is an error (WFC: No External
    Entity References).
  - Unparsed (NDATA) entities are treated like external entities.
- Parameter entities are never expanded. After the first `%pe;` reference in
  the internal subset, later `<!ENTITY>` declarations are ignored (§5.1).
  PE references inside markup declarations of the internal subset are errors
  (WFC: PEs in Internal Subset).
- Undeclared entity references are errors, except when the document has an
  external subset or a PE reference and is not `standalone="yes"`. In that case
  they are dropped (non-validating processor rule).
- Errors inside entity replacement text are reported at the position of the
  outermost entity reference in the document. The message names the entity.
- Only XML 1.0 is supported. `version="1.x"` is accepted and parsed with
  1.0 rules, so there are no XML 1.1 name or line-end rules (NEL, U+2028).
- The `MaxAttrValueLen` check runs on both the raw (source) value length and
  the normalized value length.
- Encodings: UTF-8, UTF-16LE/BE (BOM, or `<?` sniffing), and every
  ASCII-compatible encoding that `x/text/encoding/htmlindex` knows. Per WHATWG,
  ISO-8859-1 is decoded as windows-1252. UTF-32 and EBCDIC are rejected. A BOM
  wins over a conflicting `encoding=` declaration. Legacy decoders replace
  invalid bytes with U+FFFD and do not report an error.
- `doc.CharacterSet` is set to the detected encoding in WHATWG casing
  ("UTF-8", "UTF-16LE", "windows-1252", "ISO-8859-2", "Shift_JIS").
- No xml:base or xml:id processing. No XInclude.
- HTML named character references are known (HTML "Parsing XML documents")
  when the DOCTYPE public identifier is one of the XHTML/MathML ones in HTML's
  list, plus XHTML Mobile 1.1 and 1.2 as in browsers. They are character data
  (`&LT;` never starts markup) and are not counted against entity budgets
  (each expands to at most two characters).
- `Options.Charset` (transport charset) overrides the XML declaration; a BOM
  overrides both. `ParseString` takes already-decoded text (DOMParser): it
  ignores the declaration and reports UTF-8.
- Scripting: `Options.OnScript` runs after a script end tag, `Options.Abort`
  stops the parse. Scripts are marked parser-inserted. The engine
  (engine/xmldoc.go) uses this to load application/xhtml+xml, application/xml,
  text/xml and other +xml documents (not image/svg+xml).
- The children of an HTML `template` go into its template contents
  (`dom.Node.TemplateContent`), as HTML "Parsing XHTML documents" requires.

## Cross-package notes
- `<?xml-stylesheet?>` is not applied: style.StyleSheetNodes ignores
  processing instructions, the engine does not fetch their href, and webapi
  has no ProcessingInstruction.sheet (LinkStyle). WPT:
  css/cssom/xml-stylesheet-pi-*.xhtml, dom/nodes/ProcessingInstruction-escapes-1.xhtml,
  html/the-xhtml-syntax/parsing-xhtml-documents/xml-stylesheet-blocking.xhtml.
- image/svg+xml navigations still load as an image page (engine), so .svg
  testharness tests do not run their scripts.
- Cross-window documents: a frame document reached through
  iframe.contentDocument is wrapped by the parent's realm, so exceptions its
  methods throw come from the wrong global (WPT
  dom/nodes/Document-createElementNS.html, ParentNode-querySelector-All-xht.xht).
- ARCHITECTURE.md (`xml` row and the `### xml` contract) still says
  "no DTD/entity expansion beyond predefined". The parser now expands internal
  general entities from the internal subset, within strict budgets
  (`Limits.MaxEntity*`), because Illustrator SVG exports need them. Whoever
  owns ARCHITECTURE.md should update that text. The public API is a superset
  of the contract: Limits, DefaultLimits, Options, SyntaxError, Parse,
  ParseBytes, ParseString.
- The `dom.Document.CharacterSet` doc comment says it is always "UTF-8". For
  XML documents the parser stores the real source encoding (see above).
- html (from the encoding work): the tokenizer's isStripped drops C1
  controls, so Shift_JIS byte 0x80 (U+0080) is lost in documents (WPT
  encoding/legacy-mb-japanese/shift_jis, 8 subtests).
- html: html5lib tests1 "<test attribute---...>" (a very long attribute
  name) fails in html5lib_write(_single) now that document.write into a
  frame works; probably a deliberate length bound in the tokenizer.
- engine: a form POST targeting a frame never fires the frame's load event
  (WPT encoding/legacy-*/…action-encoding…).
- webapi/engine (done here, recorded for the owners): document.open/write/
  close on another window's document (iframe.contentDocument) now act on
  that window's document (webapi/document.go writeWindow), document.close of
  a script-created parser fires load at the window and the frame element
  (webapi.DocumentCloser, engine scriptParserClosed), the initial
  about:blank load of a frame fires during insertion (engine/frames.go) and
  the window registers the frame's onload attribute first
  (webapi.Window.ScanHandlers). innerHTML/createContextualFragment in XML
  documents parse with the context element's in-scope namespaces
  (webapi/parser.go parseXMLFragment), and XMLSerializer follows DOM
  Parsing's namespace algorithm.
