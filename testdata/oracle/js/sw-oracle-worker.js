// service worker of testdata/oracle/js/sw-lifecycle.html
var log = [];
addEventListener("install", function (e) { log.push("install:" + (e instanceof InstallEvent) + ":" + typeof e.waitUntil); });
addEventListener("activate", function (e) { log.push("activate:" + (e instanceof ExtendableEvent)); e.waitUntil(Promise.resolve()); });
addEventListener("fetch", function (e) {
  var u = new URL(e.request.url);
  if (u.pathname.endsWith("/frame")) {
    log.push("fetch:" + e.request.mode + ":" + e.request.destination + ":" + (e.clientId === "") + ":" + (e.resultingClientId !== ""));
    e.respondWith(new Response("<!doctype html><p id=p>from sw</p>", {headers: {"Content-Type": "text/html"}}));
  } else if (u.pathname.endsWith("/echo")) {
    e.respondWith(new Response("echo " + e.request.method + " " + e.request.mode + " " + (e.clientId !== "")));
  }
});
addEventListener("message", function (e) {
  e.waitUntil(self.clients.matchAll({includeUncontrolled: true}).then(function (cs) {
    e.source.postMessage({log: log, data: e.data, src: e.source instanceof WindowClient, type: e.source.type,
      frameType: e.source.frameType, origin: e.origin === self.location.origin, n: cs.length > 0,
      scope: self.registration.scope.endsWith("/sw-oracle-scope/"), state: self.serviceWorker.state,
      g: [typeof skipWaiting, typeof clients.claim, typeof importScripts, typeof caches, "onfetch" in self]});
  }));
});
