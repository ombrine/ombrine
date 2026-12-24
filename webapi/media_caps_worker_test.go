package webapi_test

import (
	"testing"
	"time"

	"browser/webapi/webapitest"
)

// MediaCapabilities is [Exposed=(Window,Worker)]: a dedicated worker
// has navigator.mediaCapabilities, and its answers match the window's
// (players such as shaka probe codecs off the main thread).
func TestMediaCapabilitiesInWorker(t *testing.T) {
	e := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: "https://example.test/"})
	defer e.W.Close()
	const probe = `async function probe() {
  const mc = navigator.mediaCapabilities;
  const out = [typeof MediaCapabilities, String(mc instanceof MediaCapabilities)];
  for (const ct of ['video/webm; codecs="vp09.00.10.08"', 'video/mp4; codecs="av01.0.05M.08"', 'video/x-nope; codecs="nope"']) {
    const r = await mc.decodingInfo({type: 'media-source', video: {contentType: ct, width: 640, height: 360, bitrate: 1e6, framerate: 30}});
    out.push(String(r.supported));
  }
  const a = await mc.decodingInfo({type: 'file', audio: {contentType: 'audio/webm; codecs="opus"'}});
  out.push('opus ' + a.supported);
  try { await mc.decodingInfo({video: {contentType: 'video/webm; codecs="vp9"'}}); out.push('no error') } catch (err) { out.push(err.name) }
  return out.join(',');
}`
	e.Run(probe + `
var winRes = "", wkRes = "";
probe().then(r => winRes = r, err => winRes = "ERR " + err);
var wk = new Worker(URL.createObjectURL(new Blob([` + "`" + `${probe}; probe().then(r => postMessage(r), err => postMessage("ERR " + err))` + "`" + `], {type: "text/javascript"})));
wk.onmessage = ev => wkRes = ev.data;
wk.onerror = () => wkRes = "worker error";`)
	if !e.WaitJS(10*time.Second, `winRes !== "" && wkRes !== ""`) {
		t.Fatalf("no answer: window %q worker %q\n%s", e.String("winRes"), e.String("wkRes"), e.ConsoleText())
	}
	win, wk := e.String("winRes"), e.String("wkRes")
	if want := "function,true,true,true,false,opus true,TypeError"; win != want {
		t.Errorf("window: %q, want %q", win, want)
	}
	if wk != win {
		t.Errorf("worker: %q, window: %q", wk, win)
	}
}

// decodingInfo follows Chromium (156): supported only for exactly one
// unambiguous codec (canPlayType "probably", not the legacy "vp9"
// strings), false rather than a TypeError for several codecs, and the
// result has no "configuration" member.
func TestMediaCapabilitiesAmbiguousCodecs(t *testing.T) {
	e := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: "https://example.test/"})
	defer e.W.Close()
	got := runAsync(t, e, `
const mc = navigator.mediaCapabilities, out = [];
async function one(type, kind, ct) {
  const cfg = {type};
  if (kind === 'v') cfg.video = {contentType: ct, width: 640, height: 360, bitrate: 1e6, framerate: 30};
  else cfg.audio = {contentType: ct};
  try { return (await mc.decodingInfo(cfg)).supported ? 'Y' : 'n'; } catch (err) { return err.name; }
}
for (const type of ['file', 'media-source']) {
  for (const ct of ['video/webm; codecs="vp8"', 'video/webm; codecs="vp9"', 'video/webm; codecs="vp9.0"',
      'video/webm; codecs="vp09.00.10.08"', 'video/webm', 'video/webm; codecs="vp8,opus"', 'video/mp4; codecs="avc1"'])
    out.push(await one(type, 'v', ct));
  out.push('|');
  for (const ct of ['audio/mpeg', 'audio/wav', 'audio/webm', 'audio/mp4; codecs="mp4a.40"', 'audio/mp4; codecs="mp4a.40.2"',
      'audio/mp4; codecs="mp4a.40.2,mp4a.40.5"', 'audio/webm; codecs="opus"'])
    out.push(await one(type, 'a', ct));
  out.push('/');
}
const r = await mc.decodingInfo({type: 'file', video: {contentType: 'video/webm; codecs="vp8"', width: 1, height: 1, bitrate: 1, framerate: 1}});
out.push(Object.keys(r).sort().join());
return out.join('');`)
	if want := "YnnYnnn|YnnnYnY/YnnYnnn|YnnnYnY/keySystemAccess,powerEfficient,smooth,supported"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
