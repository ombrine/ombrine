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
// Chromium runs the metadata events (durationchange, resize,
// loadedmetadata) in a task queued at HAVE_METADATA. If its main thread is
// busy (a loaded host), the ready state can already be HAVE_ENOUGH_DATA
// when the listeners run, so they read 4 instead of 1. metaSettled()
// writes "1+" for the readyState of those events (any value from 1 up),
// so only their order is checked.
function metaSettled(log) {
  return log.map(function (e) {
    var m = /^(durationchange|resize|loadedmetadata):([1-4])$/.exec(e);
    return m ? m[1] + ':1+' : e;
  });
}
