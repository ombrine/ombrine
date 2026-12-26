# reader: TODO

Results of the first evaluation (47 real pages, December 2026, judged by
hand because no Firefox was available to compare against) and what is
still open.

## Extraction gaps
- Articles split over several sibling containers that sit in different
  grid wrappers (Ars Technica's "post-content" blocks between ad rows):
  only the highest-scoring block is kept. Readability's sibling gathering
  looks only at the top candidate's parent; one level higher with a
  class-name match could join them.
- Forum threads in nested layout tables (Hacker News) keep only a few
  comments: the score of each comment is spread over its own nested
  table, and no common ancestor wins. Stack Exchange keeps the question
  and the accepted answer at best. A forum mode (repeat units of the same
  shape) would be the fix.
- Recipes whose ingredient list is built by script or lives in a tab
  (BBC Good Food brownies) lose the ingredients, although JSON-LD Recipe
  carries `recipeIngredient` and `recipeInstructions`: synthesise an
  Ingredients list from JSON-LD when the extracted text misses most of
  the ingredients.
- Short news items (under ~150 words) and portal-style pages (NHK) are
  not offered (Probe false), as in Firefox; `SetReader(true)`, `v` in
  text mode and `-dump -reader` still extract them.
- Breadcrumb lists above the title (go.dev, Marmiton) and Wikipedia
  portal icon lists at the end are kept.
- Titles from og:title keep the site suffix (" | NHKニュース",
  " - The Go Programming Language"); only `<title>` is trimmed.

- Boilerplate pass (December 2026, Neon dogfood reports): dialogs,
  aria-modal, consent/cookie/donation/newsletter/paywall/modal/
  recommendation containers and fixed overlays are dropped in every
  attempt; marquee/carousel clones deduped; line-linked verse (annotated
  lyrics) scored as text; MediaWiki headings kept; interlinear
  annotations become ruby. Still open:
  - Lyrics beat a longer Q&A section on the anonymized lyrics fixture by
    a small margin (repeated-container credit plus verse scoring): a page
    with much more secondary prose than verse still loses the verse.
  - Product pages without prose (album pages) extract the purchase
    blocks or the whole column depending on small score differences;
    neither is an article. A product mode (JSON-LD Product/MusicAlbum:
    title, track list, description) would be steadier.
  - Markdown renders a link that spans several lines (a <br> inside an
    annotated lyric link) on one line.
  - Visually hidden labels (`.sr-only`, `.visually-hidden`, etc. in
    headings): done (2026-12-25): filtered during DOM copy.
  - The engine passes only computed display: none (Options.Hidden).
    Computed position: fixed/sticky (overlays) and blockified inline
    elements (flex/grid items, which the reader now separates only by a
    case-change heuristic) would let the extractor drop overlays named
    by utility classes and space stacked spans exactly; needs an
    Options hook filled by engine/reader.go extractArticle (engine).

## Features
- No reader defaults in about:settings (the page's own toolbar stores
  them in the profile; ui owner: a settings section could edit
  `Profile.Extra("reader")`).
- No per-site "always open in reader view".
- Session restore does not remember that a tab was in reader view
  (engine histEntry.reader is not in the saved session).
- Multi-page articles (rel=next pages) are not stitched.

- Inline `<svg>` figures are dropped from reader view (an `<img>` figure is kept). Keep inline SVG figures, sanitised: no scripts, event handlers, foreignObject or external references. Found in the docs pass, 2026-12-23.
