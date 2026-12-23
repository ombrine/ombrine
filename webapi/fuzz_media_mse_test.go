package webapi_test

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	jsrt "browser/js"
	"browser/media/mediatest"
	"browser/webapi"
	"browser/webapi/webapitest"
)

const mseJSSetup = `
(function () {
  var raw = atob(segB64);
  window.__u = new Uint8Array(raw.length);
  for (var i = 0; i < raw.length; i++) window.__u[i] = raw.charCodeAt(i);
  var v = document.createElement('video');
  document.body.appendChild(v);
  var ms = (typeIdx & 4) ? new ManagedMediaSource() : new MediaSource();
  window.__ms = ms;
  window.__v = v;
  var types = [
    'video/x-fake; codecs="fakev, fakea"',
    'video/x-fake; codecs="fakev"',
    'audio/x-fake; codecs="fakea"'
  ];
  window.__types = types;
  window.__nums = [0, -0, 1, -1, 0.5, 1e20, -1e20, Infinity, -Infinity, NaN, 1e9, 1e12];
  window.__opened = false;
  window.__inv = '';
  ms.addEventListener('sourceopen', function () {
    if (window.__opened) return;
    window.__opened = true;
    try {
      window.__sb = ms.addSourceBuffer(types[typeIdx % types.length]);
    } catch (e) {}
  });
  if (typeIdx & 8) {
    v.srcObject = ms;
  } else {
    v.src = URL.createObjectURL(ms);
  }
})();
`

const mseJSStep = `
(function (op, a, b) {
  var ms = window.__ms, sb = window.__sb, u = window.__u, nums = window.__nums, types = window.__types;
  if (!sb) return;
  try {
    switch (op % 13) {
    case 0:
      sb.timestampOffset = nums[a % nums.length];
      break;
    case 1:
      sb.appendWindowStart = nums[a % nums.length];
      if (sb.appendWindowStart < 0 || Number.isNaN(sb.appendWindowStart)) {
        window.__inv = "INVARIANT: appendWindowStart became " + sb.appendWindowStart;
        return;
      }
      break;
    case 2:
      sb.appendWindowEnd = nums[a % nums.length];
      if (sb.appendWindowEnd <= sb.appendWindowStart || Number.isNaN(sb.appendWindowEnd)) {
        window.__inv = "INVARIANT: appendWindowEnd=" + sb.appendWindowEnd + " <= start=" + sb.appendWindowStart;
        return;
      }
      break;
    case 3:
      sb.mode = (a & 1) ? 'sequence' : 'segments';
      break;
    case 4:
      if (!sb.updating && u.length > 0) {
        var s = a % u.length;
        var e = s + 1 + (b % (u.length - s));
        sb.appendBuffer(u.subarray(s, e));
      }
      break;
    case 5:
      if (!sb.updating && u.length > 0) {
        sb.appendBuffer(u);
      }
      break;
    case 6:
      sb.abort();
      break;
    case 7:
      if (!sb.updating) {
        sb.remove(nums[a % nums.length], nums[b % nums.length]);
      }
      break;
    case 8:
      if (!sb.updating) {
        sb.changeType(types[a % types.length]);
      }
      break;
    case 9:
      if (!sb.updating) {
        ms.duration = nums[a % nums.length];
      }
      break;
    case 10:
      if (!sb.updating) {
        var errs = ['', 'network', 'decode'];
        var en = errs[a % 3];
        if (en === '') ms.endOfStream();
        else ms.endOfStream(en);
      }
      break;
    case 11:
      ms.setLiveSeekableRange(nums[a % nums.length], nums[b % nums.length]);
      break;
    case 12:
      ms.clearLiveSeekableRange();
      break;
    }
  } catch (e) {}
  try {
    var br = sb.buffered;
    for (var k = 0; k < br.length; k++) {
      var st = br.start(k), en = br.end(k);
      if (!(en > st)) {
        window.__inv = "INVARIANT: bad buffered range " + st + ".." + en;
        return;
      }
    }
  } catch (e) {}
})
`

// FuzzWebAPIMediaSource exercises the JS MediaSource / ManagedMediaSource /
// SourceBuffer bindings (appendBuffer, changeType, remove, abort,
// timestampOffset, appendWindowStart, appendWindowEnd, duration, endOfStream,
// setLiveSeekableRange) with extreme float64 values and arbitrary segment bytes.
func FuzzWebAPIMediaSource(f *testing.F) {
	mediatest.Register()
	spec := mediatest.Spec{Video: true, Audio: true, W: 16, H: 16, FPS: 10, Duration: 2 * time.Second}
	initSeg := mediatest.Header(spec)
	mediaSeg := mediatest.EncodeSamples(spec.Samples(0, time.Second))
	full := append(append([]byte(nil), initSeg...), mediaSeg...)

	f.Add(byte(0), []byte{5, 0, 0, 0, 1, 0, 7, 0, 4, 10, 0, 0}, full)
	f.Add(byte(4), []byte{1, 5, 0, 2, 5, 0, 5, 0, 0, 10, 0, 0}, full)
	f.Add(byte(8), []byte{5, 0, 0, 3, 1, 0, 4, 0, 100, 6, 0, 0, 8, 2, 0, 11, 0, 2, 12, 0, 0}, full)

	f.Fuzz(func(t *testing.T, typeIdx byte, ops []byte, seg []byte) {
		mediatest.Register()
		if len(ops) == 0 || len(ops) > 512 || len(seg) > 64<<10 {
			return
		}
		b64 := base64.StdEncoding.EncodeToString(seg)

		fuzzcheck.Run(t, func() {
			e := webapitest.New(t, "<!doctype html><body></body>",
				webapitest.Options{URL: "http://a.test/", Window: webapi.Options{TimeLimit: 500 * time.Millisecond}})
			defer e.W.Close()
			rt := e.W.Runtime()
			rt.SetMemoryLimit(256 << 20)
			rt.Global().Set(rt, "typeIdx", jsrt.Number(float64(typeIdx)))
			rt.Global().Set(rt, "segB64", jsrt.String(b64))
			if _, err := e.W.Eval(mseJSSetup); err != nil {
				if strings.Contains(err.Error(), "internal error") {
					t.Fatalf("setup JS error: %v", err)
				}
				return
			}
			// Advance virtual clock to fire selectResource's 0ms timer, then drain tasks for sourceopen.
			e.Advance(time.Millisecond)
			rt.RunJobs()
			e.RunTasks()
			if e.String("window.__opened") != "true" {
				t.Fatalf("sourceopen did not fire (readyState=%s)", e.String("window.__ms.readyState"))
			}

			stepFn, err := e.W.Eval(mseJSStep)
			if err != nil {
				t.Fatalf("compile step fn: %v", err)
			}
			for i := 0; i+2 < len(ops) && i < 96; i += 3 {
				if _, err := rt.Call(stepFn, jsrt.Undefined,
					jsrt.Number(float64(ops[i])),
					jsrt.Number(float64(ops[i+1])),
					jsrt.Number(float64(ops[i+2]))); err != nil {
					if strings.Contains(err.Error(), "internal error") {
						t.Fatalf("step JS error: %v", err)
					}
				}
				rt.RunJobs()
				e.RunTasks()
				rt.RunJobs()
				e.RunTasks()
				if inv := e.String("window.__inv || ''"); inv != "" {
					t.Fatalf("invariant violation: %s", inv)
				}
			}
		}, typeIdx, ops, seg)
	})
}
