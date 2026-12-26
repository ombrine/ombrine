# tui / textgrid / text mode: open items

- Frames are links (`[frame: title]`), their documents are not shown in
  the grid; following one opens it as the page.
- Wide content scrolls sideways (< >, Shift+wheel): the grid is as wide
  as the document up to textgrid.MaxCols, as long as the rows fit in
  MaxCells (very long and very wide documents get the viewport width).
- File inputs and contenteditable regions cannot be edited.
- Reader view (v, -text -reader): done (2026-12-25): updated `-reader`
  flag usage in `cmd/browser/reader.go` to cover `-dump` and `-text`.
- Inline images: kitty placements are redone on every scroll step (the
  stored image is reused); kitty's Unicode placeholders would survive
  scrolling without redraws. Sixel uses a fixed 216-colour cube, no
  dithering. Images under text are dropped (text wins), as are icons
  under 2 cells. tmux/screen get no images (no passthrough).
- Animated images show their current frame when the grid is fetched;
  <video> frames are not drawn.
- Date/time/colour/range inputs: done (2026-12-25): `engine.Doc.TextSetValue`
  now sets date, time, datetime-local, month, week, color and range values
  and dispatches input/change events.
- vt: the input goroutine (readInput) outlives Run (a blocking Read
  cannot be cancelled portably); harmless for the process, not for a
  library caller.
- Turning JavaScript on/off (J) starts a new page: the session history
  is dropped.
- Overlap: absolutely positioned text over other text can mix
  characters (opaque boxes hide what is under them, transparent ones
  do not).
- Windows console: platform/term builds and vets, untested on a real
  console.
- Security review 3 leftovers (P4): keys typed just after a page dialog
  closes still act as commands (only the first 500 ms after it opens are
  protected). `-dump` to a pipe passes page bytes unescaped (documented).
  (Autofocused fields no longer take command letters: editing needs
  Enter or i.)
- -dump: [n] markers still shift box borders on rows where a table cell
  is full (no blank to absorb the marker); lynx reserves the cells at
  layout time.
- Reading order follows the 2D layout; a linear/source-order dump
  (-linear) would help sidebars and card grids (dogfood 4, B.4 #8).
- HTTP sign-in prompts (authprompt.go) of background tabs: done
  (2026-12-25): tabs waiting in `authQueue` now show a `! ` marker in the
  tab bar and tab list (`tui/tabs.go`).
- Bidi (vt/bidi.go): the logical-order output for Terminal.app/Konsole
  inverts the bidi algorithm with a run heuristic (RTL runs reversed,
  numbers kept, brackets mirrored, LRM marks); lines mixing nested
  embeddings may still come out wrong there. Under tmux the outer
  terminal is not known (visual order is sent).
- Shop pages (amazon.fr replay, 2026-12-24), left after the text-mode
  fixes (clipped links, raised prices, screen-reader price text, image
  boxes, icon images, thumbnail frames):
  - raised cents without a separator get one only with a currency sign
    in the same element ("29<sup>99</sup> €" reads "29,99 €",
    textgrid/cents.go); other raised digits stay joined ("10²³" reads
    "1023").
  - a rating sprite outside a link leaves blank cells ("4.7      (536)");
    inside a link the hidden text labels it ("[4,3 sur…]").
  - a header search box squeezed by the wide monospace category box
    beside it shows two cells; it is edited over its neighbours
    (minEditCols), but reading its value needs editing.
  - a logo link whose only text is ".fr" (the logo is a sprite) does not
    use its aria-label.
  - the screen-reader twin rule needs the text's next sibling present
    when the text is styled; a chunk boundary between them leaves the
    twin (still one piece: "8,74€").
- In-page translation (engine/translate.go, assistant/translate.go): text
  mode has no assistant hook, so it has no translate command. When the
  assistant reaches tui, add a key binding that runs the engine's
  TranslateNext/TranslateApply loop with assistant.TranslateItems (as
  ui/translate.go does) and a "Show original" toggle (TranslateShow); the
  same rule applies: page text is sent only after the key press.
- Text-mode dogfood round 2 (2026-12-24) leftovers:
  - a link partly under an opaque overlay whose rectangle centre is
    covered loses all its cells (the visible part has no marker);
    overlapping images (collages) can leave raw alt fragments.
  - an icon button with one free cell shows one letter ("[S]"); the
    space between words is never used as room.
  - element texts (Elem.Text) are in visual order for RTL; -dump JSON
    converts them; storing logical text would be cleaner.
  - an icon-only link's label written over its box's side lines: done
    (2026-12-25): `labelEmpty` insets past border cells; `-dump [n]`
    markers can still land inside vertical text columns.
  - icon fonts on ordinary code points (emoji, letters) are not
    detected (needs the engine to know an @font-face is an icon font);
    Private Use Area glyphs and Material ligatures are handled.
  - a link whose click a script cancels leaves "loading <url>" in the
    status until the next document (fragment and javascript: links no
    longer set it).
  - a centred flex row wider than the screen puts its first links left
    of x=0 (unreachable, as in a graphical browser).
  - -dump settling (up to 3 s while requests run) can stop before a feed
    that keeps loading (weibo); empty <button>s are laid out with zero
    height (textgrid gives them a row).

- -dump: the "[N]" link-number marker is appended after the layout, so a
  link inside a bordered box (a button-styled link) pushes the box's right
  border out by the marker's width ("│  Download Ombrine[9] │", seen on
  the project website's buttons). Reserve the marker's cells in the box
  width, or put the marker outside the box. The interactive -text view
  has no markers and is fine.
- `about:passkeys` header nav (`aria-label` and `aria-current="page"`):
  done (2026-12-25); note `tui/tui.go` does not wire a password vault
  into `engine.Config` yet.
