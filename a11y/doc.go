// Package a11y is the platform-neutral accessibility model of the browser.
//
// Sources build trees of Nodes: the engine computes one per tab document
// from the DOM, computed style and layout (package a11y/axtree, following
// HTML-AAM, ARIA 1.2, core-AAM and accname 1.2), and the ui builds one for
// the browser chrome. A source sends Updates (changed nodes, removed
// nodes, events, document state) to a Mirror; Mirrors are grouped in a Hub
// and read concurrently by the platform bridges (AT-SPI2 on Linux, UI
// Automation on Windows, NSAccessibility on macOS), which forward actions
// back to the source through the Mirror's Handler.
//
// Trees are only built while the Hub is Active (an assistive technology
// is listening), so the model costs nothing otherwise.
//
// Role names are Chromium's DevTools names, so the oracle can compare our
// trees with Chromium's (cmd/oracle -a11y).
//
// The package depends only on internal/geom: platform code may import it.
package a11y
