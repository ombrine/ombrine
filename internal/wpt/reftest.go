//go:build linux

package wpt

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// readyCond is true once the document finished loading, the reftest-wait
// class is gone and fonts are not loading (wptrunner's reftest wait).
const readyCond = `document.readyState==='complete'&&!/(^|\s)reftest-wait(\s|$)/.test((document.documentElement&&document.documentElement.getAttribute('class'))||'')&&(!document.fonts||document.fonts.status!=='loading')`

var errNotReady = errors.New("reftest-wait / load did not finish")

// settle waits until readyCond holds (or the timeout expires).
func (s *session) settle(ctx context.Context, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	ictx, cancel := context.WithTimeout(ctx, min(limit, 10*time.Second))
	s.p.WaitIdle(ictx)
	cancel()
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c, cancel := context.WithTimeout(ctx, 3*time.Second)
		v, err := s.eval(c, "!!("+readyCond+")")
		cancel()
		if err == nil && v == "true" {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return errNotReady
}

// shoot renders url and returns the screenshot.
func (r *Runner) shoot(ctx context.Context, url string, limit time.Duration) (*image.RGBA, int, error) {
	s := r.newSession(url)
	defer s.close()
	s.p.Navigate(url)
	if err := s.settle(ctx, limit); err != nil {
		return nil, s.panics(), err
	}
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	img, err := s.p.Screenshot(c)
	if err != nil {
		return nil, s.panics(), err
	}
	return img, s.panics(), nil
}

const refCacheSize = 96

// refImage returns a (cached) screenshot of a reference.
func (r *Runner) refImage(ctx context.Context, url string, limit time.Duration) (*image.RGBA, error) {
	r.refMu.Lock()
	e := r.refCache[url]
	if e == nil {
		e = &refShot{}
		r.refCache[url] = e
		r.refOrder = append(r.refOrder, url)
		if len(r.refOrder) > refCacheSize {
			old := r.refOrder[0]
			r.refOrder = r.refOrder[1:]
			delete(r.refCache, old)
		}
	}
	r.refMu.Unlock()
	e.once.Do(func() {
		img, _, err := r.shoot(ctx, url, limit)
		e.img = img
		if err != nil {
			e.err = err.Error()
		}
	})
	if e.err != "" {
		return nil, errors.New(e.err)
	}
	return e.img, nil
}

// refInfo scans a reference file for its own references and fuzzy meta
// (reference chains).
func (r *Runner) refInfo(urlPath string) markupInfo {
	p := urlPath
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	fp, ok := r.srv.resolve(p)
	if !ok {
		return markupInfo{}
	}
	f, err := os.Open(fp)
	if err != nil {
		return markupInfo{}
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, maxScan))
	switch strings.ToLower(filepath.Ext(fp)) {
	case ".html", ".htm", ".xhtml", ".xht", ".xml", ".svg":
		return scanMarkup(string(b), p)
	}
	return markupInfo{}
}

func (r *Runner) runReftest(ctx context.Context, t *Test) *Result {
	res := &Result{ID: t.ID, Kind: t.Kind}
	limit := r.harnessTimeout(t)
	img, panics, err := r.shoot(ctx, r.srv.URL(t.ID, t.Secure, t.Host), limit)
	res.Panics = panics
	if err != nil {
		res.Status, res.Message = "TIMEOUT", "test: "+err.Error()
		if panics > 0 {
			res.Status = "CRASH"
		}
		return res
	}
	ok, msg, md, cnt := r.refCheck(ctx, t, img, t.Refs, t.Fuzzy, 0)
	res.MaxDiff, res.DiffPix = md, cnt
	if !ok && r.opts.ShotDir != "" {
		r.saveShots(ctx, t, img)
	}
	switch {
	case ok:
		res.Status = "PASS"
	case strings.HasPrefix(msg, "ref:"):
		res.Status, res.Message = "ERROR", msg
	default:
		res.Status, res.Message = "FAIL", msg
	}
	if panics > 0 && !ok {
		res.Status = "CRASH"
		res.Message = fmt.Sprintf("engine recovered %d panic(s); %s", panics, res.Message)
	}
	return res
}

// refCheck applies WPT's multiple-reference rule: if there are match
// references at least one must match, and every mismatch reference must
// mismatch. A matching reference that has references of its own (a
// chain) must in turn pass against them.
func (r *Runner) refCheck(ctx context.Context, t *Test, img *image.RGBA, refs []Ref, fz []Fuzzy, depth int) (bool, string, int, int) {
	var msgs []string
	md, cnt := 0, 0
	hasMatch, matched := false, false
	for _, mismatchPass := range []bool{true, false} {
		for _, ref := range refs {
			if ref.Mismatch != mismatchPass {
				continue
			}
			if !ref.Mismatch {
				hasMatch = true
				if matched {
					break
				}
			}
			rimg, err := r.refImage(ctx, r.srv.URL(ref.URL, t.Secure, t.Host), r.harnessTimeout(t))
			if err != nil {
				msgs = append(msgs, "ref: "+ref.URL+": "+err.Error())
				if ref.Mismatch {
					return false, strings.Join(msgs, "; "), md, cnt
				}
				continue
			}
			md, cnt = imageDiff(img, rimg)
			f, has := fuzzyFor(fz, ref.URL)
			eq := fuzzyEqual(md, cnt, f, has)
			if ref.Mismatch {
				if eq {
					msgs = append(msgs, fmt.Sprintf("!= %s: images are equal (max channel diff %d, %d pixels differ)", ref.URL, md, cnt))
					return false, strings.Join(msgs, "; "), md, cnt
				}
				continue
			}
			if !eq {
				msgs = append(msgs, fmt.Sprintf("== %s: max channel diff %d, %d pixels differ", ref.URL, md, cnt))
				continue
			}
			mi := r.refInfo(ref.URL)
			if len(mi.refs) == 0 || depth >= 3 {
				matched = true
				continue
			}
			if ok, m, md2, cnt2 := r.refCheck(ctx, t, rimg, mi.refs, mi.fuzzy, depth+1); ok {
				matched = true
				md, cnt = md2, cnt2
			} else {
				msgs = append(msgs, "chain via "+ref.URL+": "+m)
			}
		}
	}
	if hasMatch && !matched {
		return false, strings.Join(msgs, "; "), md, cnt
	}
	return true, "", md, cnt
}

// saveShots writes the test screenshot and the first reference's to
// ShotDir as <id>.png and <id>.ref.png.
func (r *Runner) saveShots(ctx context.Context, t *Test, img *image.RGBA) {
	name := strings.NewReplacer("/", "_", "?", "_", "&", "_", "=", "_").Replace(strings.TrimPrefix(t.ID, "/"))
	if len(name) > 200 {
		name = name[:200]
	}
	os.MkdirAll(r.opts.ShotDir, 0o755)
	write := func(fn string, im *image.RGBA) {
		f, err := os.Create(filepath.Join(r.opts.ShotDir, fn))
		if err != nil {
			return
		}
		png.Encode(f, im)
		f.Close()
	}
	write(name+".png", img)
	if len(t.Refs) > 0 {
		if rimg, err := r.refImage(ctx, r.srv.URL(t.Refs[0].URL, t.Secure, t.Host), r.harnessTimeout(t)); err == nil {
			write(name+".ref.png", rimg)
		}
	}
}

func (r *Runner) runCrashtest(ctx context.Context, t *Test) *Result {
	res := &Result{ID: t.ID, Kind: t.Kind}
	s := r.newSession(t.ID)
	defer s.close()
	s.p.Navigate(r.srv.URL(t.ID, t.Secure, t.Host))
	err := s.settle(ctx, r.harnessTimeout(t))
	res.Panics = s.panics()
	switch {
	case res.Panics > 0:
		res.Status, res.Message = "CRASH", fmt.Sprintf("engine recovered %d panic(s)", res.Panics)
	case err != nil:
		res.Status, res.Message = "TIMEOUT", err.Error()
	default:
		res.Status = "PASS"
	}
	return res
}
