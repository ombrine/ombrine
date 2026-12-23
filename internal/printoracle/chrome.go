//go:build linux

package printoracle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"browser/internal/oracle"
)

// Chrome wraps the headless Chromium of internal/oracle.
type Chrome struct {
	ch *oracle.Chrome
}

// LaunchChrome starts headless Chromium (profile under tmpRoot; "" =
// <user cache dir>/printoracle-profiles).
func LaunchChrome(tmpRoot string) (*Chrome, error) {
	exe := oracle.FindChromium()
	if exe == "" {
		return nil, errors.New("chromium not found (set $CHROME)")
	}
	if tmpRoot == "" {
		d, err := os.UserCacheDir()
		if err != nil {
			return nil, err
		}
		tmpRoot = filepath.Join(d, "printoracle-profiles")
	}
	ch, err := oracle.LaunchChrome(exe, tmpRoot)
	if err != nil {
		return nil, err
	}
	return &Chrome{ch: ch}, nil
}

// Version returns the Chromium version string.
func (c *Chrome) Version() string { return c.ch.Version }

// Close stops Chromium.
func (c *Chrome) Close() { c.ch.Close() }

// readyExpr is true once the page and its fonts have loaded.
const readyExpr = `document.readyState==='complete'&&(!document.fonts||document.fonts.status==='loaded')`

// PrintPDF loads the case in a fresh tab and returns Page.printToPDF's
// output.
func (c *Chrome) PrintPDF(ctx context.Context, srv *Server, cs *Case) ([]byte, error) {
	params, err := cs.Spec.CDPParams()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	tab, err := c.ch.NewTab(ctx, 800, 800)
	if err != nil {
		return nil, err
	}
	defer tab.Close()
	if err := tab.Navigate(ctx, srv.URL(cs)); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		v, err := tab.Eval(ctx, readyExpr)
		if err == nil && string(v) == "true" {
			break
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("load timeout (%v)", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// two animation frames so late layout (images) settles
	tab.Eval(ctx, `new Promise(r=>requestAnimationFrame(()=>requestAnimationFrame(()=>r(1))))`)
	var r struct {
		Data []byte `json:"data"` // base64, decoded by encoding/json
	}
	if err := tab.Call(ctx, "Page.printToPDF", params, &r); err != nil {
		return nil, err
	}
	if len(r.Data) == 0 {
		return nil, errors.New("printToPDF returned no data")
	}
	return r.Data, nil
}
