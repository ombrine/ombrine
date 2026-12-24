// Shared helpers of the mediarecorder cases.
function sleep(ms) { return new Promise(function (r) { setTimeout(r, ms); }); }
function ex(f) {
  try { var v = f(); return v === undefined ? 'ok' : v; } catch (e) { return (e.name || '') + ': ' + e.message; }
}
// recLog records a recorder's events ("type:state[:details]").
function recLog(m) {
  var log = [];
  m.blobs = [];
  ['start', 'stop', 'pause', 'resume', 'dataavailable', 'error'].forEach(function (t) {
    m.addEventListener(t, function (e) {
      var s = t + ':' + m.state;
      if (t == 'start') s += ':' + m.mimeType;
      if (t == 'dataavailable') {
        s += ':' + e.data.type + ':' + (e.data.size > 0) + ':' + (typeof e.timecode) + ':' + (e instanceof BlobEvent);
        m.blobs.push(e.data);
      }
      if (t == 'error') s += ':' + e.constructor.name + ':' + (e.error ? e.error.name + '/' + e.error.message : 'none');
      log.push(s);
    });
  });
  return log;
}
// waitLog resolves when the last entry of log starts with prefix.
async function waitLog(log, prefix) {
  for (var i = 0; i < 200; i++) {
    if (log.length && log[log.length - 1].indexOf(prefix) == 0) return;
    await sleep(25);
  }
}
// head returns the first bytes of a blob as hex.
async function head(b, n) {
  var u = new Uint8Array(await b.arrayBuffer());
  var s = '';
  for (var i = 0; i < Math.min(n, u.length); i++) s += ('0' + u[i].toString(16)).slice(-2);
  return s;
}
// animatedCanvasStream returns a captureStream of a canvas repainted every
// 30 ms.
function animatedCanvasStream(fps) {
  var cv = document.createElement('canvas');
  cv.width = 64; cv.height = 48;
  document.body.appendChild(cv);
  var g = cv.getContext('2d'), n = 0;
  function paint() { g.fillStyle = (n++ & 1) ? '#c00' : '#00c'; g.fillRect(0, 0, 64, 48); }
  paint();
  setInterval(paint, 30);
  return cv.captureStream(fps);
}
