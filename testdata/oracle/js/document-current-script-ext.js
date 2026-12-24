// document-current-script.html: an external classic script reports
// document.currentScript during its top-level code, in the microtasks it
// queues (they run in the checkpoint that ends the script), in a timer,
// and its chunk URL derived from currentScript.src as Turbopack does.
(function () {
  var s = document.currentScript;
  var tag = s ? s.id : "null";
  CS(tag + ":sync", s);
  CS(tag + ":src", s && s.src ? s.src.split("/").pop() : "none");
  Promise.resolve().then(function () { CS(tag + ":then", document.currentScript); });
  queueMicrotask(function () { CS(tag + ":qm", document.currentScript); });
  Promise.all([Promise.resolve(1), Promise.resolve(2)]).then(function () {
    var c = document.currentScript;
    CS(tag + ":chunk", c && c.src ? new URL(c.src).pathname.split("/").pop() : String(c));
  });
  setTimeout(function () { CS(tag + ":timeout", document.currentScript); }, 0);
})();
