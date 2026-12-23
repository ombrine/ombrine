// a classic script: import() in code it creates resolves against its URL
Promise.all([new Function('u', 'return import(u)')('./chunk.js'), (0, eval)('import("./chunk.js")')]
  .map((p) => p.then((m) => m.where, (e) => 'import failed: ' + e.name)))
  .then((r) => { window.__classic = r; window.__classicDone = true; });
