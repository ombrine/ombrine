//go:build linux

package membench

import (
	"math"
	"runtime"
	"sort"
	"strings"
)

// Heap attribution: every sampled live allocation (runtime.MemProfile)
// is booked to an owner, the first frame from the allocation site
// outwards that a rule names. A decoded bitmap allocated by image.NewRGBA
// for the tile cache is "raster tiles"; a DOM node created by a script
// is "dom", not "js".

// Owners, in report order.
var Owners = []string{
	"dom", "style", "layout", "paint", "raster tiles", "frame buffers", "images", "fonts+text",
	"js heap", "js code", "webapi", "network", "ui", "services", "media+canvas", "wasm", "other",
}

type rule struct {
	in    string // substring of "function file"
	owner string
}

// rules are tried in order on each frame; the first frame with a match
// decides. Function names are fully qualified ("browser/css.(*X).f"),
// files end with "pkg/file.go".
var rules = []rule{
	// frame-sized buffers and raster output
	{"engine/framemem.go", "frame buffers"},
	{"engine/compositor.go", "frame buffers"},
	{"engine/viewport.go", "frame buffers"},
	{"engine.(*Page).captureViewportLayer", "frame buffers"},
	{"engine/tiles.go", "raster tiles"},
	{"engine/tiletrim.go", "raster tiles"},
	{"engine/lowres.go", "raster tiles"},
	{"engine.(*Page).paintTiled", "raster tiles"},
	{"engine.(*Page).paintFrame", "frame buffers"},
	{"ui/framemem.go", "frame buffers"},
	{"ui.(*Browser).ensureBuf", "frame buffers"},
	{"platform/headless", "frame buffers"},
	// images
	{"browser/imagecodec", "images"},
	{"engine/images.go", "images"},
	{"engine/imagebudget.go", "images"},
	{"engine/imgcache", "images"},
	{"image/jpeg.", "images"},
	{"image/png.", "images"},
	{"image/gif.", "images"},
	{"golang.org/x/image/webp", "images"},
	{"golang.org/x/image/vp8", "images"},
	{"golang.org/x/image/draw", "images"},
	// fonts and text
	{"browser/gfx/text", "fonts+text"},
	{"browser/gfx/font", "fonts+text"},
	{"golang.org/x/image/font", "fonts+text"},
	{"golang.org/x/image/vector", "paint"},
	{"engine/fonts.go", "fonts+text"},
	{"engine/webfont", "fonts+text"},
	{"layout/shape", "fonts+text"},
	{"layout/textrun", "fonts+text"},
	// js
	{"browser/js/syntax", "js code"},
	{"browser/js.(*compiler)", "js code"},
	{"js/compile", "js code"},
	{"js/codecache", "js code"},
	{"js/bytecode", "js code"},
	{"browser/js/regexp", "js code"},
	{"browser/js", "js heap"},
	{"browser/wasm", "wasm"},
	{"browser/webapi", "webapi"},
	// document
	{"browser/dom", "dom"},
	{"browser/html", "dom"},
	{"browser/xml", "dom"},
	{"browser/css", "style"},
	{"browser/style", "style"},
	{"browser/anim", "style"},
	{"browser/layout", "layout"},
	{"browser/svg", "paint"},
	{"browser/gfx", "paint"},
	{"engine/render.go", "paint"},
	{"engine/paint", "paint"},
	{"engine/displaylist", "paint"},
	// network
	{"browser/netload", "network"},
	{"browser/doh", "network"},
	{"net/http", "network"},
	{"golang.org/x/net", "network"},
	{"crypto/", "network"},
	{"compress/", "network"},
	{"browser/internal/brotli", "network"},
	{"browser/internal/zstd", "network"},
	{"engine/fetch", "network"},
	{"net.", "network"},
	// the rest of the browser
	{"browser/media", "media+canvas"},
	{"browser/rtc", "media+canvas"},
	{"browser/canvas", "media+canvas"},
	{"browser/webgl", "media+canvas"},
	{"browser/contentblock", "services"},
	{"browser/profile", "services"},
	{"browser/spell", "services"},
	{"browser/internal/i18n", "services"},
	{"browser/a11y", "services"},
	{"browser/ui", "ui"},
	{"browser/platform", "ui"},
	{"browser/engine", "other"}, // engine glue not named above
}

// Site is the live bytes of one (owner, function) pair.
type Site struct {
	Owner   string `json:"owner"`
	Func    string `json:"func"`
	Bytes   int64  `json:"bytes"`
	Objects int64  `json:"objects"`
}

// Breakdown is the live heap by owner, as of the last collection.
type Breakdown struct {
	Total   int64            `json:"total"`
	Owners  map[string]int64 `json:"owners"`
	Sites   []Site           `json:"sites"`             // every (owner, deciding function), largest first
	Leaves  []Site           `json:"leaves"`            // by allocating function (owner of the stack), largest first
	Samples int              `json:"samples"`           // profile records in use
	Rate    int              `json:"rate"`              // runtime.MemProfileRate
	Unknown []Site           `json:"unknown,omitempty"` // "other" stacks, by their innermost non-runtime function
}

// scale undoes the sampling of the heap profile (as pprof does).
func scale(count, size int64, rate int) (int64, int64) {
	if count == 0 || size == 0 {
		return 0, 0
	}
	if rate <= 1 {
		return count, size
	}
	avg := float64(size) / float64(count)
	s := 1 / (1 - math.Exp(-avg/float64(rate)))
	return int64(float64(count) * s), int64(float64(size) * s)
}

func classify(fn, file string) string {
	key := fn + " " + file
	for _, r := range rules {
		if strings.Contains(key, r.in) {
			return r.owner
		}
	}
	return ""
}

// HeapBreakdown attributes the live heap. Call after two collections so
// that the profile is current.
func HeapBreakdown() Breakdown {
	n, _ := runtime.MemProfile(nil, true)
	var recs []runtime.MemProfileRecord
	for {
		recs = make([]runtime.MemProfileRecord, n+200)
		var ok bool
		if n, ok = runtime.MemProfile(recs, true); ok {
			recs = recs[:n]
			break
		}
	}
	rate := runtime.MemProfileRate
	b := Breakdown{Owners: map[string]int64{}, Rate: rate}
	type key struct{ owner, fn string }
	sites := map[key]*Site{}
	leaves := map[key]*Site{}
	unknown := map[key]*Site{}
	add := func(m map[key]*Site, k key, objs, bytes int64) {
		s := m[k]
		if s == nil {
			s = &Site{Owner: k.owner, Func: k.fn}
			m[k] = s
		}
		s.Bytes += bytes
		s.Objects += objs
	}
	for i := range recs {
		r := &recs[i]
		objs, bytes := scale(r.InUseObjects(), r.InUseBytes(), rate)
		if bytes <= 0 {
			continue
		}
		b.Samples++
		owner, fn, leaf, first := "", "", "", ""
		frames := runtime.CallersFrames(r.Stack())
		for {
			f, more := frames.Next()
			if f.Function != "" {
				if leaf == "" && !strings.HasPrefix(f.Function, "runtime.") {
					leaf = f.Function
				}
				if first == "" && !strings.HasPrefix(f.Function, "runtime.") {
					first = f.Function
				}
				if o := classify(f.Function, f.File); o != "" {
					owner, fn = o, f.Function
					break
				}
			}
			if !more {
				break
			}
		}
		if owner == "" {
			owner, fn = "other", first
			add(unknown, key{"other", first}, objs, bytes)
		}
		b.Total += bytes
		b.Owners[owner] += bytes
		add(sites, key{owner, fn}, objs, bytes)
		add(leaves, key{owner, leaf}, objs, bytes)
	}
	flat := func(m map[key]*Site, max int) []Site {
		out := make([]Site, 0, len(m))
		for _, s := range m {
			out = append(out, *s)
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].Bytes != out[j].Bytes {
				return out[i].Bytes > out[j].Bytes
			}
			return out[i].Func < out[j].Func
		})
		if len(out) > max {
			out = out[:max]
		}
		return out
	}
	b.Sites = flat(sites, 400)
	b.Leaves = flat(leaves, 400)
	b.Unknown = flat(unknown, 40)
	return b
}
