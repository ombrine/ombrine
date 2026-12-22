var r = [];
importScripts();
importScripts("worker-imports-lib.js", "worker-imports-lib.js");
r.push(libValue, libScript);
try { importScripts("worker-imports-missing.js"); } catch (e) { r.push(e.name); }
try { importScripts("http://["); } catch (e) { r.push(e.name); }
try { importScripts(URL.createObjectURL(new Blob(["throw new RangeError('lib-throw')"], {type: "text/javascript"}))); } catch (e) { r.push(e.name + ":" + e.message); }
var ok = "unset";
importScripts(URL.createObjectURL(new Blob(["ok = 'blob-ran'"], {type: "text/javascript"})));
r.push(ok);
import("./worker-imports-dep.js").then(function (m) { r.push(m.dep); postMessage(r.join("|")); }, function (e) { r.push("dyn:" + e.name); postMessage(r.join("|")); });
