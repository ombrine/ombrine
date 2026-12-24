// Package reader extracts the article of a web page (reader view), in the
// spirit of Mozilla's Readability: the title, byline, date, lead image and
// main content, keeping figures with captions, code blocks, tables and
// lists, and dropping ads, navigation, comments, share widgets, dialogs,
// consent and fundraising banners, fixed overlays and marquee clones.
//
// The extractor never touches the page's DOM. It copies the body into a
// small private tree (bounded in nodes, depth and text), scores and
// prunes that copy, and finally rebuilds the content as a fresh DOM from
// an allowlist of elements and attributes: no scripts, styles, event
// handlers, forms, frames or embedded objects survive, every URL is made
// absolute and limited to http(s), mailto and fragments (images: http(s)
// and raster data: URLs), and ids are renamed so they cannot clash with
// the reader page's own. Article.Page renders that tree as a complete,
// script-free reader page (the browser loads it like any document, so
// images go through the normal image pipeline); Article.Markdown and
// Article.Text serve agents, the assistant and text output.
//
// Hostile input: every walk is iterative or depth-bounded, the private
// tree is capped (Limits), and the work of one extraction is charged to
// a step budget, after which Extract stops with ErrTooComplex.
package reader
