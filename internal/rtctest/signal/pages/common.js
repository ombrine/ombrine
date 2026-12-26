// Shared code of the WebRTC test pages (loopback.html, call.html,
// capture.html). Test-only; served by internal/rtctest/signal.
'use strict';

const Q = new URLSearchParams(location.search);
function qbool(name, def) {
  const v = Q.get(name);
  if (v === null || v === '') return def;
  return v === '1' || v === 'true' || v === 'yes';
}
function randomId() {
  return 'p' + Math.random().toString(36).slice(2, 10);
}

const CFG = {
  room: Q.get('room') || 'test',
  peer: Q.get('peer') || randomId(),
  audio: qbool('audio', true),
  video: qbool('video', true),
  dc: qbool('dc', true),
  fake: qbool('fake', false),
  codec: (Q.get('codec') || '').toUpperCase(),
  report: qbool('report', false),
  stun: Q.get('stun') || '',
  width: +(Q.get('width') || 640),
  height: +(Q.get('height') || 360),
  fps: +(Q.get('fps') || 30),
};

// ---- log ----
const LOG = [];
function log(...args) {
  const line = (performance.now() / 1000).toFixed(3) + ' ' + args.map(a =>
    typeof a === 'string' ? a : (a instanceof Error ? a.name + ': ' + a.message : JSON.stringify(a))).join(' ');
  LOG.push(line);
  if (LOG.length > 200) LOG.shift();
  const el = document.getElementById('log');
  if (el) el.textContent = LOG.slice(-60).join('\n');
  console.log(line);
}
window.addEventListener('error', e => log('error', e.message));
window.addEventListener('unhandledrejection', e => log('unhandled', String(e.reason && e.reason.message || e.reason)));

// ---- fake sources ----
// Video: a moving pattern plus a frame counter drawn as a 16-bit block
// code in the top-left corner (row 0: counter bits MSB first, white = 1;
// row 1: alternating white/black sync pattern). The block size is width/40,
// so the code survives scaling and compression.
// Audio: a 440 Hz tone with a 1 kHz burst (50 ms) at the start of every
// second.
let fakeCtx = null;
function fakeMedia(wantAudio, wantVideo) {
  const stream = new MediaStream();
  if (wantVideo) {
    const c = document.createElement('canvas');
    c.width = CFG.width; c.height = CFG.height;
    const g = c.getContext('2d');
    let n = 0;
    const draw = () => {
      const w = c.width, h = c.height, b = w / 40;
      g.fillStyle = '#204060'; g.fillRect(0, 0, w, h);
      const x = (n * 4) % w;
      g.fillStyle = '#e0a020'; g.fillRect(x, h / 3, w / 8, h / 3);
      g.fillStyle = '#fff'; g.font = (h / 8) + 'px sans-serif'; g.fillText(String(n), w / 2, h - h / 8);
      for (let i = 0; i < 16; i++) {
        g.fillStyle = ((n >> (15 - i)) & 1) ? '#fff' : '#000';
        g.fillRect(i * b, 0, b, b);
        g.fillStyle = (i & 1) ? '#000' : '#fff';
        g.fillRect(i * b, b, b, b);
      }
      n = (n + 1) & 0xffff;
    };
    // captureStream(0) + requestFrame: exactly one captured frame per
    // drawn counter value, so a gap in the received marker is a real drop.
    const vs = c.captureStream(0);
    const vt = vs.getVideoTracks()[0];
    const tick = () => { draw(); if (vt.requestFrame) vt.requestFrame(); };
    tick();
    setInterval(tick, 1000 / CFG.fps);
    stream.addTrack(vt);
  }
  if (wantAudio) {
    fakeCtx = fakeCtx || new AudioContext();
    fakeCtx.resume().catch(() => {});
    const dest = fakeCtx.createMediaStreamDestination();
    const tone = fakeCtx.createOscillator(); tone.frequency.value = 440;
    const tg = fakeCtx.createGain(); tg.gain.value = 0.25;
    tone.connect(tg).connect(dest);
    const burst = fakeCtx.createOscillator(); burst.frequency.value = 1000;
    const bg = fakeCtx.createGain(); bg.gain.value = 0;
    burst.connect(bg).connect(dest);
    tone.start(); burst.start();
    let next = Math.ceil(fakeCtx.currentTime) + 1;
    const schedule = () => {
      while (next < fakeCtx.currentTime + 2) {
        bg.gain.setValueAtTime(0.5, next);
        bg.gain.setValueAtTime(0, next + 0.05);
        next += 1;
      }
    };
    schedule();
    setInterval(schedule, 500);
    dest.stream.getAudioTracks().forEach(t => stream.addTrack(t));
  }
  return stream;
}

async function getMedia(wantAudio, wantVideo) {
  if (!wantAudio && !wantVideo) return new MediaStream();
  if (CFG.fake) return fakeMedia(wantAudio, wantVideo);
  return navigator.mediaDevices.getUserMedia({
    audio: wantAudio,
    video: wantVideo ? { width: CFG.width, height: CFG.height, frameRate: CFG.fps } : false,
  });
}

// ---- codec preference ----
function preferCodec(transceiver, codec) {
  if (!codec || !transceiver.setCodecPreferences || !window.RTCRtpReceiver || !RTCRtpReceiver.getCapabilities) return false;
  const kind = transceiver.receiver.track.kind;
  const caps = RTCRtpReceiver.getCapabilities(kind);
  if (!caps) return false;
  const want = kind + '/' + codec.toLowerCase();
  const first = caps.codecs.filter(c => c.mimeType.toLowerCase() === want);
  if (!first.length) { log('codec not available', codec); return false; }
  const rest = caps.codecs.filter(c => c.mimeType.toLowerCase() !== want);
  transceiver.setCodecPreferences(first.concat(rest));
  return true;
}

// ---- remote video check ----
class VideoCheck {
  constructor(video) {
    this.video = video;
    this.canvas = document.createElement('canvas');
    this.g = this.canvas.getContext('2d', { willReadFrequently: true });
    this.frames = 0; this.markerValid = 0; this.markerInvalid = 0;
    this.lastMarker = -1; this.gaps = 0; this.reorders = 0; this.repeats = 0;
    this.maxFreezeMs = 0; this.lastFrameAt = 0; this.started = 0;
    this.window = []; // frame times within the last second
    this.width = 0; this.height = 0;
    if (video.requestVideoFrameCallback) {
      const cb = (now) => { this.onFrame(now); video.requestVideoFrameCallback(cb); };
      video.requestVideoFrameCallback(cb);
      this.mode = 'rvfc';
    } else {
      this.mode = 'poll';
      this.prevHash = -1;
      setInterval(() => {
        const m = this.readMarker(true);
        if (m && m.hash !== this.prevHash) { this.prevHash = m.hash; this.onFrame(performance.now(), m); }
      }, 10);
    }
  }
  readMarker(withHash) {
    const v = this.video, w = v.videoWidth, h = v.videoHeight;
    if (!w || !h) return null;
    const b = w / 40;
    const rows = Math.max(2, Math.ceil(2 * b));
    if (this.canvas.width !== w || this.canvas.height !== rows) { this.canvas.width = w; this.canvas.height = rows; }
    try { this.g.drawImage(v, 0, 0, w, rows, 0, 0, w, rows); } catch (e) { return null; }
    const d = this.g.getImageData(0, 0, w, rows).data;
    const lum = (x, y) => { const i = (Math.floor(y) * w + Math.floor(x)) * 4; return (d[i] * 3 + d[i + 1] * 6 + d[i + 2]) / 10; };
    // Average the central half of each block (up to 5x5 points) and derive the
    // threshold from the sync row, matching internal/rtctest/check/marker.go.
    const blockMean = (col, row) => {
      const x0 = col * b + b / 4, y0 = row * b + b / 4, span = b / 2;
      const n = Math.max(1, Math.min(5, Math.floor(span)));
      let sum = 0;
      for (let j = 0; j < n; j++) {
        for (let i = 0; i < n; i++) {
          const fx = n > 1 ? x0 + span * i / (n - 1) * 0.999 : x0 + span / 2;
          const fy = n > 1 ? y0 + span * j / (n - 1) * 0.999 : y0 + span / 2;
          sum += lum(fx, fy);
        }
      }
      return sum / (n * n);
    };
    const syncMeans = new Array(16);
    let white = 0, black = 0;
    for (let i = 0; i < 16; i++) {
      syncMeans[i] = blockMean(i, 1);
      if ((i & 1) === 0) white += syncMeans[i];
      else black += syncMeans[i];
    }
    white /= 8; black /= 8;
    const thr = (white + black) / 2;
    let sync = (white - black) >= 40;
    for (let i = 0; i < 16 && sync; i++) {
      if ((syncMeans[i] > thr) !== ((i & 1) === 0)) sync = false;
    }
    let value = 0;
    for (let i = 0; i < 16; i++) {
      value = (value << 1) | (blockMean(i, 0) > thr ? 1 : 0);
    }
    let hash = 0;
    if (withHash) for (let i = 0; i < d.length; i += 64) hash = (hash * 31 + d[i]) | 0;
    return { value, sync, hash, w, h };
  }
  onFrame(now, m) {
    if (!this.started) this.started = now;
    if (this.lastFrameAt) this.maxFreezeMs = Math.max(this.maxFreezeMs, now - this.lastFrameAt);
    this.lastFrameAt = now;
    this.frames++;
    this.window.push(now);
    while (this.window.length && this.window[0] < now - 1000) this.window.shift();
    m = m || this.readMarker(false);
    if (!m) return;
    this.width = m.w; this.height = m.h;
    if (!m.sync) { this.markerInvalid++; return; }
    this.markerValid++;
    if (this.lastMarker >= 0) {
      const delta = (m.value - this.lastMarker + 0x10000) & 0xffff;
      if (delta === 0) this.repeats++;
      else if (delta > 0x8000) this.reorders++;
      else if (delta > 1) this.gaps += delta - 1;
    }
    this.lastMarker = m.value;
  }
  report() {
    const now = performance.now();
    return {
      mode: this.mode, frames: this.frames,
      fps: this.window.filter(t => t >= now - 1000).length,
      width: this.width, height: this.height,
      maxFreezeMs: Math.round(this.maxFreezeMs),
      sinceLastFrameMs: this.lastFrameAt ? Math.round(now - this.lastFrameAt) : null,
      marker: { valid: this.markerValid, invalid: this.markerInvalid, last: this.lastMarker,
                missing: this.gaps, reordered: this.reorders, repeated: this.repeats },
    };
  }
}

// ---- remote audio check ----
let checkCtx = null;
class AudioCheck {
  constructor(stream) {
    checkCtx = checkCtx || new AudioContext();
    checkCtx.resume().catch(() => {});
    this.ctx = checkCtx;
    this.src = this.ctx.createMediaStreamSource(stream);
    this.an = this.ctx.createAnalyser();
    this.an.fftSize = 4096;
    this.an.smoothingTimeConstant = 0;
    this.src.connect(this.an);
    this.freq = new Float32Array(this.an.frequencyBinCount);
    this.time = new Float32Array(this.an.fftSize);
    this.samples = 0; this.silent = 0; this.hist = {}; this.lastHz = 0; this.lastDb = -Infinity; this.maxRms = 0; this.lastRms = 0;
    this.timer = setInterval(() => this.sample(), 50);
  }
  sample() {
    this.an.getFloatFrequencyData(this.freq);
    this.an.getFloatTimeDomainData(this.time);
    let s = 0; for (const v of this.time) s += v * v;
    const rms = Math.sqrt(s / this.time.length);
    this.lastRms = rms; this.maxRms = Math.max(this.maxRms, rms);
    this.samples++;
    if (rms < 1e-4) { this.silent++; return; }
    let best = 0;
    for (let i = 1; i < this.freq.length; i++) if (this.freq[i] > this.freq[best]) best = i;
    // Parabolic interpolation around the peak bin (dB values).
    let off = 0;
    if (best > 0 && best < this.freq.length - 1) {
      const a = this.freq[best - 1], b = this.freq[best], c = this.freq[best + 1];
      const den = a - 2 * b + c;
      if (den < 0) off = Math.max(-0.5, Math.min(0.5, 0.5 * (a - c) / den));
    }
    const hz = (best + off) * this.ctx.sampleRate / this.an.fftSize;
    this.lastHz = Math.round(hz); this.lastDb = this.freq[best];
    const bucket = Math.round(hz / 10) * 10;
    this.hist[bucket] = (this.hist[bucket] || 0) + 1;
  }
  report() {
    const top = Object.entries(this.hist).sort((a, b) => b[1] - a[1]).slice(0, 4).map(([hz, n]) => ({ hz: +hz, n }));
    return { samples: this.samples, silentSamples: this.silent, dominantHz: top.length ? top[0].hz : 0, top,
             lastHz: this.lastHz, lastDb: Math.round(this.lastDb), rms: +this.lastRms.toFixed(4), maxRms: +this.maxRms.toFixed(4),
             contextState: this.ctx.state };
  }
}

// ---- data channel ping ----
function attachPing(dc) {
  const st = { label: dc.label, state: dc.readyState, sent: 0, received: 0, rttLastMs: null, rttAvgMs: null, rttMaxMs: 0 };
  let sum = 0, n = 0, seq = 0;
  dc.onopen = () => { st.state = dc.readyState; log('dc open', dc.label); };
  dc.onclose = () => { st.state = dc.readyState; };
  dc.onmessage = (e) => {
    let m; try { m = JSON.parse(e.data); } catch (_) { return; }
    if (m.t === 'ping') { dc.send(JSON.stringify({ t: 'pong', ts: m.ts, seq: m.seq })); }
    else if (m.t === 'pong') {
      const rtt = performance.now() - m.ts;
      st.received++; st.rttLastMs = +rtt.toFixed(2); sum += rtt; n++; st.rttAvgMs = +(sum / n).toFixed(2);
      st.rttMaxMs = Math.max(st.rttMaxMs, +rtt.toFixed(2));
    }
  };
  setInterval(() => {
    st.state = dc.readyState;
    if (dc.readyState === 'open') { dc.send(JSON.stringify({ t: 'ping', ts: performance.now(), seq: seq++ })); st.sent++; }
  }, 500);
  return st;
}

// ---- stats ----
async function statsSnapshot(pc) {
  const out = { inbound: {}, outbound: {}, pair: null, at: performance.now() };
  let rep;
  try { rep = await pc.getStats(); } catch (e) { out.error = String(e); return out; }
  const byId = new Map();
  rep.forEach(s => byId.set(s.id, s));
  let pairId = null;
  rep.forEach(s => { if (s.type === 'transport' && s.selectedCandidatePairId) pairId = s.selectedCandidatePairId; });
  rep.forEach(s => {
    if (!pairId && s.type === 'candidate-pair' && s.nominated && s.state === 'succeeded') pairId = s.id;
    const codec = s.codecId && byId.get(s.codecId);
    if (s.type === 'inbound-rtp') {
      out.inbound[s.kind + ':' + s.ssrc] = {
        kind: s.kind, codec: codec ? codec.mimeType : null, bytes: s.bytesReceived || 0, packets: s.packetsReceived || 0,
        packetsLost: s.packetsLost || 0, jitter: s.jitter || 0, framesDecoded: s.framesDecoded, framesDropped: s.framesDropped,
        framesReceived: s.framesReceived, width: s.frameWidth, height: s.frameHeight, fps: s.framesPerSecond,
        concealedSamples: s.concealedSamples, totalSamplesReceived: s.totalSamplesReceived, nackCount: s.nackCount,
        pliCount: s.pliCount, keyFramesDecoded: s.keyFramesDecoded,
      };
    } else if (s.type === 'outbound-rtp') {
      out.outbound[s.kind + ':' + s.ssrc + (s.rid ? ':' + s.rid : '')] = {
        kind: s.kind, codec: codec ? codec.mimeType : null, bytes: s.bytesSent || 0, packets: s.packetsSent || 0,
        framesEncoded: s.framesEncoded, width: s.frameWidth, height: s.frameHeight, fps: s.framesPerSecond,
        qualityLimitationReason: s.qualityLimitationReason, retransmittedPackets: s.retransmittedPacketsSent,
        targetBitrate: s.targetBitrate, rid: s.rid,
      };
    }
  });
  if (pairId) {
    const p = byId.get(pairId);
    if (p) {
      const l = byId.get(p.localCandidateId) || {}, r = byId.get(p.remoteCandidateId) || {};
      out.pair = { state: p.state, local: l.candidateType, remote: r.candidateType, protocol: l.protocol,
                   relayProtocol: l.relayProtocol, rttMs: p.currentRoundTripTime != null ? +(p.currentRoundTripTime * 1000).toFixed(1) : null,
                   availableOutgoingBitrate: p.availableOutgoingBitrate, bytesSent: p.bytesSent, bytesReceived: p.bytesReceived };
    }
  }
  return out;
}

function statsDelta(cur, prev) {
  if (!prev) return null;
  const dt = (cur.at - prev.at) / 1000;
  if (dt <= 0) return null;
  const d = { seconds: +dt.toFixed(2), inbound: {}, outbound: {} };
  for (const [k, v] of Object.entries(cur.inbound)) {
    const p = prev.inbound[k] || {};
    d.inbound[k] = { kbps: Math.round((v.bytes - (p.bytes || 0)) * 8 / dt / 1000), packets: v.packets - (p.packets || 0),
                     packetsLost: v.packetsLost - (p.packetsLost || 0),
                     framesDecoded: v.framesDecoded != null ? v.framesDecoded - (p.framesDecoded || 0) : undefined,
                     framesDropped: v.framesDropped != null ? v.framesDropped - (p.framesDropped || 0) : undefined,
                     concealedSamples: v.concealedSamples != null ? v.concealedSamples - (p.concealedSamples || 0) : undefined };
  }
  for (const [k, v] of Object.entries(cur.outbound)) {
    const p = prev.outbound[k] || {};
    d.outbound[k] = { kbps: Math.round((v.bytes - (p.bytes || 0)) * 8 / dt / 1000), packets: v.packets - (p.packets || 0),
                      framesEncoded: v.framesEncoded != null ? v.framesEncoded - (p.framesEncoded || 0) : undefined };
  }
  return d;
}

// ---- report plumbing ----
let latestReport = { ready: false };
window.__rtcReport = () => latestReport;
function postReport(rep) {
  if (!CFG.report) return;
  fetch('/report?room=' + encodeURIComponent(CFG.room) + '&peer=' + encodeURIComponent(CFG.peer),
        { method: 'POST', body: JSON.stringify(rep), headers: { 'Content-Type': 'application/json' } }).catch(() => {});
}

function iceServers() {
  return CFG.stun ? [{ urls: CFG.stun }] : [];
}

// pcReport collects the report of one peer connection entry
// {pc, dc (ping state), video (VideoCheck), audio (AudioCheck), prev}.
async function pcReport(e) {
  const pc = e.pc;
  const snap = await statsSnapshot(pc);
  const delta = statsDelta(snap, e.prev);
  e.prev = snap;
  return {
    signalingState: pc.signalingState, iceConnectionState: pc.iceConnectionState,
    connectionState: pc.connectionState, iceGatheringState: pc.iceGatheringState,
    selectedPair: snap.pair, totals: { inbound: snap.inbound, outbound: snap.outbound }, delta,
    dc: e.dc || null, video: e.video ? e.video.report() : null, audio: e.audio ? e.audio.report() : null,
  };
}
