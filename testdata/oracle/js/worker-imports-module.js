import twice, { dep } from "./worker-imports-dep.js";
const dyn = await import("./worker-imports-dep.js");
let imp = "none";
try { importScripts("worker-imports-lib.js"); } catch (e) { imp = e.name; }
postMessage(["module", dep, twice(21), dyn.dep === dep, typeof self.libValue, imp, typeof window, this === undefined, import.meta.url.split("/").pop(), name].join("|"));
