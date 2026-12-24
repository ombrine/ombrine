onmessage = function(e) {
  var d = e.data;
  if (d.op == "wait") {
    var a = new Int32Array(d.sab);
    postMessage("waiting");
    var r = Atomics.wait(a, 0, 0, 5000);
    postMessage({r: r, v: a[0], sab: typeof SharedArrayBuffer, iso: crossOriginIsolated, len: d.sab.byteLength});
  } else if (d.op == "mem") {
    var u = new Uint8Array(d.mem.buffer);
    u[3] = 77;
    var old = d.mem.grow(1);
    postMessage({old: old, len: d.mem.buffer.byteLength, frozen: Object.isFrozen(d.mem.buffer), tag: Object.prototype.toString.call(d.mem.buffer)});
  }
};
