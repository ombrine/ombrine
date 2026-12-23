# tui / textgrid / text mode: open items

- ARCHITECTURE.md does not list the text-mode packages yet (lead):
  textgrid (cell grid from a layout tree), tui (terminal browser),
  tui/vt (escape decoding, screen diffing, sanitising), platform/term
  (termios / Windows console). Engine hooks: Config.TextMode/TextImages/
  OnTextFrame, Doc.TextGrid/TextActivate/TextFocus/TextSetValue/
  TextSubmit/TextSelectOption/TextScrollTo (engine/textgrid.go), the
  cell font (gfx/text/cellface.go).
- Frames are links (`[frame: title]`), their documents are not shown in
  the grid; following one opens it as the page.
- The grid is as wide as the terminal: content wider than the viewport
  (overflowing tables, pre) is cut, not horizontally scrollable.
- No tabs; no sixel/kitty images; file inputs and contenteditable
  regions cannot be edited.
- Turning JavaScript on/off (J) starts a new page: the session history
  is dropped.
- Overlap: absolutely positioned text over other text can mix
  characters (opaque boxes hide what is under them, transparent ones
  do not).
- Windows console: platform/term builds and vets, untested on a real
  console.
- Security review 3 leftovers (P4): keys typed just after a page dialog
  closes still act as commands (only the first 500 ms after it opens are
  protected); a page-autofocused text field takes command letters as
  text. `-dump` to a pipe passes page bytes unescaped (documented).
