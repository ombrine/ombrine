// Shared by the media cases: records the media events of an element
// (without the timing-dependent progress/suspend/stalled/timeupdate) with
// the readyState seen by each listener.
var LOGGED = ['loadstart', 'abort', 'error', 'emptied', 'loadedmetadata', 'loadeddata', 'canplay',
  'canplaythrough', 'playing', 'waiting', 'seeking', 'seeked', 'ended', 'durationchange', 'play',
  'pause', 'ratechange', 'resize', 'volumechange'];
function mediaLog(el, log) {
  LOGGED.forEach(function (t) {
    el.addEventListener(t, function () { log.push(t + ':' + el.readyState); });
  });
  return log;
}
// Starts are clamped at 0: Chromium reports the AAC encoder delay of an
// MP4 as a negative buffered start (-0.02), which we do not emulate.
function ranges(r) {
  var out = [];
  for (var i = 0; i < r.length; i++) out.push(Math.max(0, r.start(i)).toFixed(2) + '-' + r.end(i).toFixed(2));
  return out.join(' ');
}
function snapshot(el) {
  return {
    readyState: el.readyState, networkState: el.networkState, paused: el.paused, ended: el.ended,
    seeking: el.seeking, error: el.error && el.error.code,
    duration: isFinite(el.duration) ? +el.duration.toFixed(2) : String(el.duration),
    currentTime: +el.currentTime.toFixed(2), buffered: ranges(el.buffered), seekable: ranges(el.seekable),
    videoWidth: el.videoWidth, videoHeight: el.videoHeight
  };
}
