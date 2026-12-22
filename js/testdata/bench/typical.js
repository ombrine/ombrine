// typical.js: mixed "app startup" workload (IIFE modules, closures, getters, spread, classes, sorting, Maps, try/catch, optional chaining, promises). Written for browser-go; public domain / 0BSD
"use strict";
const ITER = 80;
const MODULES = 150;

// ---- module-pattern IIFEs ----
const Util = (function () {
  let counter = 0;
  const memo = new Map();
  function uid(prefix = "id") { return `${prefix}-${++counter}`; }
  function memoize(fn) {
    return (...args) => {
      const key = args.join("\u0000");
      if (memo.has(key)) return memo.get(key);
      const v = fn(...args);
      memo.set(key, v);
      return v;
    };
  }
  const debounceLike = (fn) => { let last; return (x) => (last === x ? undefined : fn((last = x))); };
  const reset = () => { counter = 0; memo.clear(); };
  return { uid, memoize, debounceLike, reset, get count() { return counter; } };
})();

const Bus = (() => {
  const handlers = new Map();
  return {
    on(evt, fn) {
      if (!handlers.has(evt)) handlers.set(evt, []);
      handlers.get(evt).push(fn);
      return () => handlers.set(evt, handlers.get(evt).filter((f) => f !== fn));
    },
    emit(evt, ...payload) {
      let n = 0;
      for (const fn of handlers.get(evt) ?? []) { fn(...payload); n++; }
      return n;
    },
    clear: () => handlers.clear(),
  };
})();

const Registry = (function () {
  const defs = new Map();
  let instances = new Map();
  function define(name, deps, factory) { defs.set(name, { name, deps, factory }); }
  function resolve(name, stack = []) {
    if (instances.has(name)) return instances.get(name);
    const def = defs.get(name);
    if (!def) throw new ReferenceError(`unknown module ${name}`);
    if (stack.includes(name)) throw new Error(`cycle: ${[...stack, name].join(" -> ")}`);
    const deps = def.deps.map((d) => resolve(d, [...stack, name]));
    const inst = def.factory(...deps);
    instances.set(name, inst);
    return inst;
  }
  return { define, resolve, reset() { defs.clear(); instances = new Map(); }, get size() { return defs.size; } };
})();

// ---- class hierarchy ----
class Component {
  constructor(props = {}) {
    this.id = Util.uid(this.constructor.name.toLowerCase());
    this.props = { visible: true, ...this.constructor.defaults, ...props };
    this.children = [];
    Component.count++;
  }
  static get defaults() { return { width: 100, height: 20 }; }
  add(...kids) { this.children.push(...kids); return this; }
  get area() { return this.props.visible ? this.props.width * this.props.height : 0; }
  totalArea() { return this.children.reduce((s, c) => s + c.totalArea(), this.area); }
  describe() { return `${this.constructor.name}#${this.id}`; }
  validate() { if (this.props.width < 0) throw new RangeError(`${this.describe()} negative width`); }
}
Component.count = 0;
class Container extends Component {
  static get defaults() { return { ...super.defaults, padding: 4, height: 0 }; }
  get area() { return super.area + this.props.padding * 2; }
  describe() { return `[${super.describe()} (${this.children.length})]`; }
}
class Button extends Component {
  static get defaults() { return { ...super.defaults, label: "OK", width: 80 }; }
  click() { return Bus.emit("click", this.props.label, this.id); }
  describe() { return `${super.describe()}:${this.props.label}`; }
}
class Input extends Component {
  constructor(props) { super(props); this._value = props?.value ?? ""; }
  get value() { return this._value; }
  set value(v) { const old = this._value; this._value = String(v).trim(); Bus.emit("change", this.id, old, this._value); }
  validate() {
    super.validate();
    if (this.props.required && !this._value.trim()) throw new TypeError(`${this.id} is required`);
  }
}

// ---- app definition ----
function defineModules() {
  Registry.define("config", [], () => Object.freeze({
    locale: "en", currency: "EUR", features: { search: true, beta: { enabled: false } },
  }));
  Registry.define("i18n", ["config"], (cfg) => {
    const table = { greeting: "Hello, {name}!", items: "{n} items", total: "Total: {amount} {cur}" };
    const fmt = Util.memoize((key, ...vals) => {
      let i = 0;
      return (table[key] ?? key).replace(/\{(\w+)\}/g, () => String(vals[i++] ?? cfg.currency));
    });
    return { fmt };
  });
  for (let i = 0; i < MODULES; i++) {
    const deps = ["config", "i18n"];
    if (i > 0) deps.push(`m${(i * 7) % i}`);
    if (i > 3) deps.push(`m${i - 3}`);
    Registry.define(`m${i}`, deps, (cfg, i18n, a, b) => ({
      name: `m${i}`,
      weight: (a?.weight ?? 1) + (b?.weight ?? 0) % 1000 + i,
      label: i18n.fmt("items", i % 13),
      enabled: cfg.features?.beta?.enabledFor?.(i) ?? i % 2 === 0,
      render: () => `<m${i}>${a?.name ?? "-"}</m${i}>`,
    }));
  }
}

function buildUi(modules) {
  const root = new Container({ width: 800 });
  for (const [idx, m] of modules.entries()) {
    const panel = new Container({ width: 200 + (idx % 5) * 10 });
    panel.add(new Button({ label: m.name }), new Input({ value: idx % 4 === 0 ? "  " : ` ${m.label} `, required: idx % 11 !== 0 }));
    if (m.enabled) panel.add(new Component({ height: idx % 9 }));
    root.add(panel);
  }
  return root;
}

function walkTree(node, visit, depth = 0) {
  visit(node, depth);
  node.children.forEach((c) => walkTree(c, visit, depth + 1));
}

function startup(round) {
  Util.reset();
  Registry.reset();
  Bus.clear();
  defineModules();
  const modules = [];
  for (let i = 0; i < MODULES; i++) modules.push(Registry.resolve(`m${i}`));

  let clicks = 0, changes = 0;
  const offClick = Bus.on("click", (label) => { clicks += label.length; });
  Bus.on("change", (id, oldV, newV) => { changes += newV.length - (oldV?.length ?? 0); });

  const ui = buildUi(modules);
  const kinds = new Map();
  let errors = 0, maxDepth = 0;
  walkTree(ui, (n, depth) => {
    kinds.set(n.constructor.name, (kinds.get(n.constructor.name) ?? 0) + 1);
    maxDepth = Math.max(maxDepth, depth);
    try {
      n.validate();
    } catch (e) {
      if (e instanceof TypeError) errors++;
      else throw e;
    } finally {
      if (n instanceof Button && depth === 2) n.click();
    }
    if (n instanceof Input && n.value.length > 7) n.value = n.value.toUpperCase() + " ";
  });
  offClick();
  const clicked = ui.children[0]?.children[0]?.click?.() ?? -1;

  // Sorting, reduce and Map iteration.
  const sorted = [...modules].sort((a, b) => b.weight - a.weight || a.name.localeCompare(b.name));
  const topNames = sorted.slice(0, 3).map(({ name }) => name).join(",");
  const byBucket = modules.reduce((acc, m) => {
    const k = m.weight % 7;
    (acc[k] = acc[k] || []).push(m);
    return acc;
  }, {});
  let bucketSum = 0;
  for (const [k, list] of Object.entries(byBucket)) bucketSum += Number(k) * list.length;
  let kindKey = "";
  for (const [k, v] of [...kinds].sort(([a], [b]) => (a < b ? -1 : 1))) kindKey += `${k}${v}`;

  const settings = Object.assign({}, { theme: "dark" }, { round }, { nested: { ...{ a: 1 }, b: 2 } });
  const { theme, nested: { b = 0 } = {}, missing = "none" } = settings;
  const html = modules.filter((m) => m.enabled).map((m) => m.render()).join("").length;

  return {
    area: ui.totalArea(),
    errors, maxDepth, clicks, clicked, changes, topNames, bucketSum, kindKey, html,
    extra: `${theme}${b}${missing}${Util.count}${Registry.size}`,
  };
}

let summary = "";
for (let r = 0; r < ITER; r++) {
  const s = startup(r);
  summary = Object.entries(s).map(([k, v]) => `${k}=${v}`).join(";");
}

// Asynchronous tail: runs in the microtask queue after the script body (no timers needed).
// The result is published on globalThis.typicalAsync; a rejection means a failed check.
async function loadChunk(name, n) {
  const data = await Promise.resolve(Array.from({ length: n }, (_, i) => i * n));
  return { name, sum: data.reduce((a, b) => a + b, 0) };
}
globalThis.typicalAsync = Promise.all([loadChunk("a", 50), loadChunk("b", 80)])
  .then((chunks) => chunks.map((c) => c.sum))
  .then(([a, b]) => {
    if (a + b !== 61250 + 252800) throw new Error("async self-check failed: " + (a + b));
    return a + b;
  })
  .catch((e) => { throw e; })
  .finally(() => {});

let h = 0;
for (let i = 0; i < summary.length; i++) h = (Math.imul(h, 31) + summary.charCodeAt(i)) | 0;
const EXPECTED = "typical -1077903583 components=42080";
const result = `typical ${h} components=${Component.count}`;
if (result !== EXPECTED) throw new Error("typical self-check failed: " + result + " :: " + summary);
result;
