const metaOK = import.meta.url.indexOf('/dynamic-import-function-base/loader.js') >= 0;
const fn = new Function('u', 'return import(u)');
const ev = (0, eval)('(u) => import(u)');
const direct = eval('(u) => import(u)');
Promise.all([fn('./chunk.js'), ev('./chunk.js'), direct('./chunk.js')].map((p) => p.then((m) => m.where, (e) => 'import failed: ' + e.name)))
  .then((r) => { window.__module = r.concat(metaOK); window.__moduleDone = true; });
