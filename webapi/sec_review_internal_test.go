package webapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"math/big"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/dom"
	"browser/gfx/text"
	"browser/internal/origin"
	"browser/js"
	"browser/layout"
	"browser/netload"
	"browser/profile/idb"
	"browser/style"
)

// W-12b: swSchemeOK must NOT treat plaintext http://127.evil.example as
// a potentially trustworthy loopback host.
func TestSecSWSchemeOK127Domain(t *testing.T) {
	for _, raw := range []string{
		"http://127.evil.example/sw.js",
		"http://127.0.0.1.evil.example/sw.js",
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if swSchemeOK(u) {
			t.Errorf("swSchemeOK(%q) = true, want false", raw)
		}
	}
	for _, raw := range []string{
		"http://127.0.0.1/sw.js",
		"http://127.0.0.2:8080/sw.js",
		"http://[::1]/sw.js",
		"http://localhost/sw.js",
		"https://example.test/sw.js",
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if !swSchemeOK(u) {
			t.Errorf("swSchemeOK(%q) = false, want true", raw)
		}
	}
}

// W-14: muteScriptURL must fail closed past 10,000 entries (never
// un-mute cross-origin scripts).
func TestSecMutedScriptFailsClosedAtCap(t *testing.T) {
	w := &Window{}
	u, _ := url.Parse("https://app.test/")
	w.SetEffectiveOrigin(origin.FromURL(u))
	for i := 0; i < 10005; i++ {
		w.muteScriptURL("https://cdn.test/s" + itoaSmall(i) + ".js")
	}
	if !w.mutedScript("https://victim.test/private.js") {
		t.Errorf("10001st cross-origin script failed open (mutedScript=false)")
	}
	if w.mutedScript("https://app.test/own.js") {
		t.Errorf("same-origin script should not be muted on overflow")
	}
}

// W-18a: serializeMessage must count transferred ArrayBuffer bytes in
// m.bytes so port/remote message queues charge netBudget.
func TestSecTransferArrayBufferCountedInBytes(t *testing.T) {
	d := dom.NewDocument()
	d.URL = "https://example.test/"
	w := NewWindow(&minHost{doc: d, now: time.Now()}, Options{})
	defer w.Close()

	abVal, err := w.Eval(`new ArrayBuffer(65536)`)
	if err != nil {
		t.Fatal(err)
	}
	abObj := abVal.Object()
	m, err := w.serializeMessage(abVal, []*js.Object{abObj})
	if err != nil {
		t.Fatalf("serializeMessage: %v", err)
	}
	if m.bytes < 65536 {
		t.Errorf("transferred 65536-byte ArrayBuffer recorded only m.bytes=%d", m.bytes)
	}
}

// W-20c: performance.memory cache must not be shared across windows.
func TestSecMemoryInfoNotSharedAcrossWindows(t *testing.T) {
	d1 := dom.NewDocument()
	d1.URL = "https://site-a.test/"
	now := time.Unix(1700000000, 0)
	w1 := NewWindow(&minHost{doc: d1, now: now}, Options{})
	defer w1.Close()

	// Grow w1's heap well above the 10 MB floor (~24 MB of ArrayBuffers).
	_, err := w1.Eval(`var junk = []; for (var i = 0; i < 24; i++) junk.push(new Uint8Array(1024 * 1024));`)
	if err != nil {
		t.Fatal(err)
	}
	u1, _ := w1.heapSizes()

	d2 := dom.NewDocument()
	d2.URL = "https://site-b.test/"
	w2 := NewWindow(&minHost{doc: d2, now: now.Add(time.Second)}, Options{})
	defer w2.Close()
	u2, _ := w2.heapSizes()

	if u1 <= 10000000 {
		t.Fatalf("expected w1 heap > 10 MB bucket, got u1=%d", u1)
	}
	if u1 <= u2 {
		t.Errorf("w2 (empty window) saw w1's cached heap size: u1=%d, u2=%d", u1, u2)
	}
}

// W-24b: Creating many blob URLs for the same Blob must refcount the
// underlying blobData so one tab cannot exhaust process-wide maxBlobURLBytes.
func TestSecBlobURLDedupBytes(t *testing.T) {
	d := dom.NewDocument()
	d.URL = "https://blob-dedup.test/"
	w := NewWindow(&minHost{doc: d, now: time.Now()}, Options{})
	defer w.Close()

	b := &blobData{data: make([]byte, 1<<20)}
	blobStore.Lock()
	before := blobStore.bytes
	blobStore.Unlock()

	for i := 0; i < 50; i++ {
		if _, err := w.registerBlobURL(b); err != nil {
			t.Fatalf("registerBlobURL %d: %v", i, err)
		}
	}
	blobStore.Lock()
	after := blobStore.bytes
	blobStore.Unlock()

	if delta := after - before; delta > 2<<20 {
		t.Errorf("50 URLs for one 1 MiB blob added %d bytes to blobStore.bytes (expected <= 1 MiB)", delta)
	}
}

// minHost is a minimal Host for internal unit tests.
type minHost struct {
	doc *dom.Document
	now time.Time
}

func (h *minHost) Document() *dom.Document                      { return h.doc }
func (h *minHost) Resolver() *style.Resolver                    { return nil }
func (h *minHost) Layout() *layout.Tree                         { return nil }
func (h *minHost) Loader() *netload.Loader                      { return nil }
func (h *minHost) Fonts() *text.FontDB                          { return nil }
func (h *minHost) BaseURL() *url.URL                            { return nil }
func (h *minHost) Navigate(string, bool)                        {}
func (h *minHost) HistoryGo(int)                                {}
func (h *minHost) PushState(any, string, string, bool)          {}
func (h *minHost) PostTask(string, func())                      {}
func (h *minHost) RequestRender()                               {}
func (h *minHost) ImageFor(*dom.Node) image.Image               { return nil }
func (h *minHost) Viewport() (float64, float64)                 { return 800, 600 }
func (h *minHost) Scroll() (float64, float64)                   { return 0, 0 }
func (h *minHost) ScrollTo(float64, float64)                    {}
func (h *minHost) Storage(bool) Storage                         { return nil }
func (h *minHost) Dialog(string, string, string) (string, bool) { return "", false }
func (h *minHost) Console(string, string)                       {}
func (h *minHost) Now() time.Time                               { return h.now }

// Review finding 3: EncodeMultipartWith must emit valid multipart without a
// dangling header when hitting MaxBlobSize, and bound field/file names.
func TestSecEncodeMultipartCapWellFormed(t *testing.T) {
	// 1. Entry 1 fits, Entry 2 exceeds MaxBlobSize: must produce well-formed
	// multipart containing only Entry 1 (no dangling header / missing CRLF).
	big := make([]byte, MaxBlobSize)
	entries := []FormEntry{
		{Name: "ok", Value: "1"},
		{Name: "huge", File: &FormFile{Name: "big.bin", Type: "application/octet-stream", Data: big}},
	}
	body, ct := EncodeMultipartWith(entries, "UTF-8")
	if len(body) > MaxBlobSize {
		t.Fatalf("body length %d exceeds MaxBlobSize %d", len(body), MaxBlobSize)
	}
	parsed, err := parseFormBody(body, ct)
	if err != nil {
		t.Fatalf("parseFormBody failed on capped multipart: %v", err)
	}
	if len(parsed) != 1 || parsed[0].Name != "ok" || parsed[0].Value != "1" {
		t.Fatalf("capped multipart parsed as %+v, want single entry {ok 1}", parsed)
	}

	// 2. Entry with huge Name exceeding MaxBlobSize must not allocate past MaxBlobSize.
	hugeName := strings.Repeat("n", MaxBlobSize+1024)
	body2, ct2 := EncodeMultipartWith([]FormEntry{{Name: hugeName, Value: "v"}}, "UTF-8")
	if len(body2) > MaxBlobSize {
		t.Fatalf("huge-name body length %d exceeds MaxBlobSize %d", len(body2), MaxBlobSize)
	}
	parsed2, err := parseFormBody(body2, ct2)
	if err != nil {
		t.Fatalf("parseFormBody failed on huge-name multipart: %v", err)
	}
	if len(parsed2) != 0 {
		t.Fatalf("huge-name multipart parsed %d entries, want 0", len(parsed2))
	}
}

// Review finding 4: IndexedDB multiEntry key extraction must bound repeated
// invalid arrays and check svString byte size before utf16.Encode.
func TestSecIDBMultiEntrySharedInvalidArrayAndBigString(t *testing.T) {
	// 1. Distinct wrappers around a shared 100k-element invalid array:
	// without charging svArrayElems against budget.elems, 150 iterations
	// allocate ~960 MB and take seconds.
	const badLen = 100000
	bad := &sval{kind: svArray, length: badLen, keys: make([]string, badLen), vals: make([]*sval, badLen)}
	one := &sval{kind: svNumber, f: 1}
	undef := &sval{kind: svUndefined}
	for i := 0; i < badLen; i++ {
		bad.keys[i] = strconv.Itoa(i)
		bad.vals[i] = one
	}
	bad.vals[0] = undef

	const outerLen = 150
	outer := &sval{kind: svArray, length: outerLen, keys: make([]string, outerLen), vals: make([]*sval, outerLen)}
	for i := 0; i < outerLen; i++ {
		wrap := &sval{kind: svArray, length: 1, keys: []string{"0"}, vals: []*sval{bad}}
		outer.keys[i] = strconv.Itoa(i)
		outer.vals[i] = wrap
	}
	doc := &sval{kind: svObject, keys: []string{"k"}, vals: []*sval{outer}}
	kp := idb.KeyPath{Kind: idb.KeyPathString, Paths: []string{"k"}}

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	_, _, _ = extractKey(doc, kp, true)
	elapsed := time.Since(start)
	runtime.ReadMemStats(&after)
	allocMB := float64(after.TotalAlloc-before.TotalAlloc) / (1 << 20)
	if allocMB > 64 {
		t.Errorf("extractKey(multiEntry) allocated %.1f MiB (> 64 MiB) in %v", allocMB, elapsed)
	}

	// 2. svString exceeding maxKeyBytes must reject before utf16.Encode allocates.
	bigStr := &sval{kind: svString, s: strings.Repeat("a", maxKeyBytes+1<<20)}
	runtime.ReadMemStats(&before)
	if _, ok := svToKey(bigStr, map[*sval]bool{}, 0, newKeyBudget()); ok {
		t.Fatalf("svToKey accepted string exceeding maxKeyBytes")
	}
	runtime.ReadMemStats(&after)
	if got := after.TotalAlloc - before.TotalAlloc; got > 1<<20 {
		t.Errorf("svToKey(oversized string) allocated %d bytes before rejecting", got)
	}
}

type evictHost struct {
	minHost
	mu      sync.Mutex
	reasons []string
	posted  []func()
}

func (h *evictHost) EvictFromBFCache(reason string) {
	h.mu.Lock()
	h.reasons = append(h.reasons, reason)
	h.mu.Unlock()
}

func (h *evictHost) PostTask(_ string, fn func()) {
	h.mu.Lock()
	h.posted = append(h.posted, fn)
	h.mu.Unlock()
}

// Review finding 7: bfEvict on a dedicated worker must not race with lazy
// parent.frames() initialization on the parent window's goroutine.
func TestSecBFEvictWorkerNoDataRace(t *testing.T) {
	d := dom.NewDocument()
	d.URL = "https://bf-race.test/"
	eh := &evictHost{minHost: minHost{doc: d, now: time.Now()}}
	parent := NewWindow(eh, Options{})
	defer parent.Close()

	// Ensure parent.fr is nil right before the concurrent race so
	// parent.frames() writes parent.fr concurrently with worker.bfEvict.
	if _, err := parent.Eval(`var wk = new Worker("data:text/javascript,");`); err != nil {
		t.Fatalf("new Worker: %v", err)
	}
	v, err := parent.Eval(`wk`)
	if err != nil {
		t.Fatalf("get wk: %v", err)
	}
	wo := v.Object().Host().(*workerObj)
	if wo.h == nil {
		t.Fatal("worker handle is nil")
	}
	// Construct a minimal worker Window sharing the handle as a live worker does.
	wkWin := &Window{wk: &workerScope{h: wo.h}}
	parent.SetFrozen(true)
	parent.fr = nil

	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		wkWin.bfEvict("broadcastchannel-message")
	}()
	go func() {
		defer wg.Done()
		<-start
		_ = parent.frames()
	}()
	close(start)
	wg.Wait()

	eh.mu.Lock()
	got := append([]string(nil), eh.reasons...)
	eh.mu.Unlock()
	if len(got) != 1 || got[0] != "broadcastchannel-message" {
		t.Errorf("expected eviction [broadcastchannel-message], got %v", got)
	}
}

type nonCancelCtx struct{ context.Context }

func (nonCancelCtx) Value(any) any { return nil }

// Review finding 8: canvas.captureStream() must stop its context.AfterFunc
// when the track ends so long-lived pages do not leak AfterFunc registrations.
func TestSecCanvasCaptureStreamNoAfterFuncLeak(t *testing.T) {
	d := dom.NewDocument()
	d.URL = "https://cap-leak.test/"
	eh := &evictHost{minHost: minHost{doc: d, now: time.Now()}}
	w := NewWindow(eh, Options{})
	defer w.Close()

	// Wrap w.ctx so context.AfterFunc spawns a goroutine per active callback;
	// calling stop() cancels it immediately on track.stop().
	w.ctx = nonCancelCtx{w.ctx}
	runtime.GC()
	base := runtime.NumGoroutine()

	_, err := w.Eval(`(function(){
		var c = document.createElement("canvas");
		for (var i = 0; i < 40; i++) {
			var s = c.captureStream(0);
			s.getTracks()[0].stop();
		}
	})()`)
	if err != nil {
		t.Fatalf("captureStream loop: %v", err)
	}
	// Drain posted cleanup tasks and allow stopped goroutines to exit.
	eh.mu.Lock()
	tasks := eh.posted
	eh.posted = nil
	eh.mu.Unlock()
	for _, fn := range tasks {
		fn()
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= base+8 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if delta := runtime.NumGoroutine() - base; delta > 8 {
		t.Errorf("canvas.captureStream() leaked %d AfterFunc goroutines after track.stop()", delta)
	}
}

// Review finding 10: decodeAudioData must invoke errorCallback and reject
// asynchronously via w.Post when waDecodePending is full.
func TestSecDecodeAudioDataFullQueueAsyncError(t *testing.T) {
	// Fill the global pending semaphore completely for this test.
	var held int
	for {
		select {
		case waDecodePending <- struct{}{}:
			held++
		default:
			goto filled
		}
	}
filled:
	defer func() {
		for i := 0; i < held; i++ {
			<-waDecodePending
		}
	}()

	d := dom.NewDocument()
	d.URL = "https://audio.test/"
	eh := &evictHost{minHost: minHost{doc: d, now: time.Now()}}
	w := NewWindow(eh, Options{})
	defer w.Close()

	syncGot, err := w.Eval(`(function(){
		var ctx = new OfflineAudioContext(1, 128, 8000);
		window.__cbErr = "";
		window.__pErr = "";
		ctx.decodeAudioData(new ArrayBuffer(8), null, function(e){ window.__cbErr = e.name; })
			.catch(function(e){ window.__pErr = e.name; });
		return window.__cbErr;
	})()`)
	if err != nil {
		t.Fatalf("decodeAudioData eval: %v", err)
	}
	if syncGot.StringValue() != "" {
		t.Errorf("decodeAudioData invoked errorCallback synchronously: got %q", syncGot.StringValue())
	}

	eh.mu.Lock()
	tasks := eh.posted
	eh.posted = nil
	eh.mu.Unlock()
	for _, fn := range tasks {
		fn()
	}
	w.PerformMicrotaskCheckpoint()

	cbErr, _ := w.Eval(`window.__cbErr`)
	pErr, _ := w.Eval(`window.__pErr`)
	if cbErr.StringValue() != "QuotaExceededError" || pErr.StringValue() != "QuotaExceededError" {
		t.Errorf("async error delivery failed: cbErr=%q pErr=%q", cbErr.StringValue(), pErr.StringValue())
	}
}

// Review finding 11: cspScriptElementRequest and CrossOriginSetting must use
// GetAttrNoNS so namespaced attributes cannot spoof integrity or crossorigin.
func TestSecNamespacedIntegrityAndCrossOriginIgnored(t *testing.T) {
	d := dom.NewDocument()
	el := d.CreateElement("script")
	el.SetAttributeNS("http://evil.ns", "integrity", "sha256-spoofed")
	el.SetAttributeNS("http://evil.ns", "crossorigin", "use-credentials")

	if got := cspScriptElementRequest(el).Integrity; got != "" {
		t.Errorf("cspScriptElementRequest read namespaced integrity=%q, want empty", got)
	}
	if got := CrossOriginSetting(el); got != CORSNone {
		t.Errorf("CrossOriginSetting read namespaced crossorigin=%v, want CORSNone", got)
	}

	el2 := d.CreateElement("script")
	el2.SetAttribute("integrity", "sha256-real")
	el2.SetAttribute("crossorigin", "use-credentials")
	if got := cspScriptElementRequest(el2).Integrity; got != "sha256-real" {
		t.Errorf("cspScriptElementRequest missed real integrity=%q", got)
	}
	if got := CrossOriginSetting(el2); got != CORSUseCredentials {
		t.Errorf("CrossOriginSetting missed real crossorigin=%v", got)
	}
}

// Review finding 11: SubtleCrypto.wrapKey must charge algHeldBytes(p) to
// netBudget (falling back to synchronous execution when the budget is exceeded).
func TestSecSubtleWrapKeyAlgHeldBytesBudget(t *testing.T) {
	d := dom.NewDocument()
	d.URL = "https://crypto.test/"
	eh := &evictHost{minHost: minHost{doc: d, now: time.Now()}}
	w := NewWindow(eh, Options{})
	defer w.Close()

	// Build a 4096-bit RSA public key modulus (valid odd 512-byte big-endian int)
	// so importKey("jwk", ...) succeeds instantly and opMode returns modeHeavy.
	modBytes := bytes.Repeat([]byte{0xff}, 512)
	modB64 := base64.RawURLEncoding.EncodeToString(modBytes)
	eB64 := base64.RawURLEncoding.EncodeToString(big.NewInt(65537).Bytes())

	// Shrink the window's netBudget limit below our 4096-byte RSA-OAEP label.
	nb := w.netBudget()
	nb.mu.Lock()
	nb.limit = 1024
	nb.mu.Unlock()

	_, err := w.Eval(`
		window.__wrapSettledSync = false;
		var aesKey, rsaPub;
		crypto.subtle.importKey("raw", new Uint8Array(16), "AES-GCM", true, ["encrypt"])
			.then(k => { aesKey = k; return crypto.subtle.importKey("jwk", {
				kty: "RSA", n: "` + modB64 + `", e: "` + eB64 + `"
			}, { name: "RSA-OAEP", hash: "SHA-256" }, false, ["wrapKey"]); })
			.then(k => { rsaPub = k; });
	`)
	if err != nil {
		t.Fatalf("key import eval: %v", err)
	}
	w.PerformMicrotaskCheckpoint()

	// Call wrapKey with a 4096-byte label (> nb.limit=1024). With algHeldBytes(p)
	// passed to s.runN, nb.chargeSync fails and wrapKey falls back to modeSync,
	// settling synchronously on the event loop instead of posting a background task.
	_, err = w.Eval(`
		crypto.subtle.wrapKey("raw", aesKey, rsaPub, {
			name: "RSA-OAEP",
			label: new Uint8Array(4096)
		}).then(function(){ window.__wrapSettledSync = true; }, function(){ window.__wrapSettledSync = true; });
	`)
	if err != nil {
		t.Fatalf("wrapKey eval: %v", err)
	}
	w.PerformMicrotaskCheckpoint()

	got, _ := w.Eval(`window.__wrapSettledSync`)
	if !got.BoolValue() {
		t.Errorf("wrapKey queued a 4096-byte RSA-OAEP label off-loop despite netBudget limit=1024 (algHeldBytes not charged)")
	}
}

// Review finding 12: compileSlot must pass the window's interrupt hook to
// syntax.ParseFunctionPartsInterruptible so huge on* attributes abort cleanly.
func TestSecEventHandlerCompileInterruptible(t *testing.T) {
	d := dom.NewDocument()
	d.URL = "https://events.test/"
	d.ScriptingEnabled = true
	w := NewWindow(&minHost{doc: d, now: time.Now()}, Options{})
	defer w.Close()

	el := d.CreateElement("div")
	d.AppendChild(el)
	slot := &handlerSlot{
		target:  el,
		el:      el,
		typ:     "click",
		src:     strings.Repeat("a;", 5000),
		pending: true,
	}
	// Pre-mark the host poll as interrupted so ParseFunctionPartsInterruptible
	// aborts with syntax.ErrInterrupted and does not compile or report SyntaxError.
	w.hostPoll.intr = &js.InterruptedError{}
	w.compileSlot(slot)
	w.hostPoll.intr = nil
	if !slot.fn.IsNull() {
		t.Errorf("compileSlot compiled handler despite pending interrupt: fn=%v", slot.fn)
	}
}
