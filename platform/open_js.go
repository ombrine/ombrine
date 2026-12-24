//go:build js && wasm

package platform

import "browser/platform/web"

// Open returns the web page's canvas window (platform/web): the browser
// compiled to WebAssembly has one window, drawn into the hosting page.
func Open(title string, w, h int) (Window, error) { return OpenWith(title, w, h, OpenOptions{}) }

// OpenWith is Open; the page's canvas has no placement to restore.
func OpenWith(title string, w, h int, _ OpenOptions) (Window, error) {
	win, err := web.Open(title, w, h)
	if err != nil {
		return nil, err
	}
	return win, nil
}
