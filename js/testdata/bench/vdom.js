// vdom.js: framework-like virtual DOM (h(), keyed diff/patch onto a fake DOM; closures, spread, destructuring, Map/Set). Written for browser-go; public domain / 0BSD
"use strict";
const ITER = 2;
const ROWS = 1000;

// ---- Fake DOM ----
const stats = { create: 0, insert: 0, remove: 0, attr: 0, text: 0 };
class FakeNode {
  constructor(tag) {
    this.tag = tag;
    this.attrs = Object.create(null);
    this.parentNode = null;
    this.firstChild = this.lastChild = null;
    this.nextSibling = this.previousSibling = null;
    this.childCount = 0;
    this.text = "";
    this.listeners = new Map();
    stats.create++;
  }
  appendChild(c) { return this.insertBefore(c, null); }
  insertBefore(c, ref) {
    if (ref !== null && ref.parentNode !== this) throw new Error("insertBefore: ref is not a child");
    if (c.parentNode !== null) c.parentNode.removeChild(c);
    const prev = ref === null ? this.lastChild : ref.previousSibling;
    c.previousSibling = prev;
    c.nextSibling = ref;
    if (prev === null) this.firstChild = c; else prev.nextSibling = c;
    if (ref === null) this.lastChild = c; else ref.previousSibling = c;
    c.parentNode = this;
    this.childCount++;
    stats.insert++;
    return c;
  }
  removeChild(c) {
    if (c.parentNode !== this) throw new Error("removeChild: not a child");
    const { previousSibling: prev, nextSibling: next } = c;
    if (prev === null) this.firstChild = next; else prev.nextSibling = next;
    if (next === null) this.lastChild = prev; else next.previousSibling = prev;
    c.parentNode = c.nextSibling = c.previousSibling = null;
    this.childCount--;
    stats.remove++;
    return c;
  }
  get childNodes() {
    const out = [];
    for (let c = this.firstChild; c !== null; c = c.nextSibling) out.push(c);
    return out;
  }
  setAttribute(k, v) { this.attrs[k] = String(v); stats.attr++; }
  removeAttribute(k) { delete this.attrs[k]; stats.attr++; }
  addEventListener(type, fn) { this.listeners.set(type, fn); }
  removeEventListener(type) { this.listeners.delete(type); }
  set textContent(t) {
    while (this.firstChild !== null) this.removeChild(this.firstChild);
    this.text = t;
    stats.text++;
  }
  get textContent() { return this.text + this.childNodes.map((c) => c.textContent).join(""); }
}
const fakeDocument = { createElement: (tag) => new FakeNode(tag), createTextNode: (t) => { const n = new FakeNode("#text"); n.text = t; return n; } };

// ---- Virtual DOM ----
const TEXT = Symbol("text");
function h(tag, props, ...children) {
  const flat = children.flat(Infinity).filter((c) => c !== null && c !== false && c !== undefined)
    .map((c) => (typeof c === "object" ? c : { tag: TEXT, props: {}, children: [], text: String(c) }));
  const { key = null, ...rest } = props ?? {};
  return { tag, key, props: rest, children: flat, dom: null };
}

function setProp(dom, name, value, old) {
  if (name.startsWith("on")) {
    const type = name.slice(2).toLowerCase();
    if (old !== undefined) dom.removeEventListener(type);
    if (value !== undefined) dom.addEventListener(type, value);
  } else if (value === undefined || value === false) {
    dom.removeAttribute(name);
  } else {
    dom.setAttribute(name === "className" ? "class" : name, value === true ? "" : value);
  }
}

function mount(v) {
  if (v.tag === TEXT) return (v.dom = fakeDocument.createTextNode(v.text));
  const dom = fakeDocument.createElement(v.tag);
  for (const [k, val] of Object.entries(v.props)) setProp(dom, k, val, undefined);
  for (const c of v.children) dom.appendChild(mount(c));
  return (v.dom = dom);
}

function patchProps(dom, oldP, newP) {
  for (const k of Object.keys(oldP)) if (!(k in newP)) setProp(dom, k, undefined, oldP[k]);
  for (const [k, val] of Object.entries(newP)) if (oldP[k] !== val) setProp(dom, k, val, oldP[k]);
}

function patch(parent, oldV, newV) {
  if (oldV.tag !== newV.tag || oldV.key !== newV.key) {
    const dom = mount(newV);
    parent.insertBefore(dom, oldV.dom);
    parent.removeChild(oldV.dom);
    return;
  }
  const dom = (newV.dom = oldV.dom);
  if (newV.tag === TEXT) {
    if (oldV.text !== newV.text) dom.textContent = newV.text;
    return;
  }
  patchProps(dom, oldV.props, newV.props);
  patchChildren(dom, oldV.children, newV.children);
}

const sameNode = (a, b) => a.key === b.key && a.tag === b.tag;

function patchChildren(dom, oldCh, newCh) {
  let os = 0, ns = 0, oe = oldCh.length - 1, ne = newCh.length - 1;
  // Common prefix and suffix.
  while (os <= oe && ns <= ne && sameNode(oldCh[os], newCh[ns])) patch(dom, oldCh[os++], newCh[ns++]);
  while (os <= oe && ns <= ne && sameNode(oldCh[oe], newCh[ne])) patch(dom, oldCh[oe--], newCh[ne--]);
  if (os > oe) {
    const ref = ne + 1 < newCh.length ? newCh[ne + 1].dom : null;
    for (let i = ns; i <= ne; i++) dom.insertBefore(mount(newCh[i]), ref);
    return;
  }
  if (ns > ne) {
    for (let i = os; i <= oe; i++) dom.removeChild(oldCh[i].dom);
    return;
  }
  // General case: key map; walk new children right to left, moving as needed.
  const byKey = new Map();
  for (let i = os; i <= oe; i++) byKey.set(oldCh[i].key ?? `#${i}`, oldCh[i]);
  const used = new Set();
  let ref = ne + 1 < newCh.length ? newCh[ne + 1].dom : null;
  for (let i = ne; i >= ns; i--) {
    const nv = newCh[i];
    const ov = byKey.get(nv.key ?? `#${i - ns + os}`);
    if (ov !== undefined && ov.tag === nv.tag && !used.has(ov)) {
      used.add(ov);
      patch(dom, ov, nv);
      if (nv.dom.nextSibling !== ref) dom.insertBefore(nv.dom, ref);
    } else {
      dom.insertBefore(mount(nv), ref);
    }
    ref = nv.dom;
  }
  for (const ov of byKey.values()) if (!used.has(ov)) dom.removeChild(ov.dom);
}

// ---- App ----
const ADJ = ["pretty", "large", "big", "small", "tall", "short", "long", "handsome", "plain", "quaint"];
const NOUN = ["table", "chair", "house", "bbq", "desk", "car", "pony", "cookie", "sandwich", "burger"];
let nextId = 1;
const buildData = (n) => Array.from({ length: n }, (_, i) => ({ id: nextId++, label: `${ADJ[i % ADJ.length]} ${NOUN[(i * 7) % NOUN.length]}` }));

function createStore(initial) {
  let state = initial;
  const subs = new Set();
  return {
    get: () => state,
    set(update) {
      state = { ...state, ...update(state) };
      subs.forEach((fn) => fn(state));
    },
    subscribe: (fn) => (subs.add(fn), () => subs.delete(fn)),
  };
}

const Row = ({ item, selected, onSelect }) =>
  h("tr", { key: item.id, className: selected ? "danger" : undefined },
    h("td", { className: "col-md-1" }, item.id),
    h("td", { className: "col-md-4" }, h("a", { onClick: () => onSelect(item.id) }, item.label)),
    h("td", { className: "col-md-1" }, h("span", { className: "glyphicon", "aria-hidden": true })));

const App = ({ rows, selected }, actions) =>
  h("div", { className: "container" },
    h("h1", null, "rows: ", rows.length),
    h("table", { className: "table" },
      h("tbody", null, rows.map((item) => Row({ item, selected: item.id === selected, onSelect: actions.select })))));

function runRound() {
  const root = fakeDocument.createElement("div");
  const store = createStore({ rows: [], selected: 0 });
  const actions = { select: (id) => store.set(() => ({ selected: id })) };
  let vtree = null;
  const render = (state) => {
    const next = App(state, actions);
    if (vtree === null) root.appendChild(mount(next));
    else patch(root, vtree, next);
    vtree = next;
  };
  const unsubscribe = store.subscribe(render);
  store.set(() => ({ rows: buildData(ROWS) }));
  // Update every 10th row.
  store.set(({ rows }) => ({ rows: rows.map((r, i) => (i % 10 === 0 ? { ...r, label: r.label + " !!!" } : r)) }));
  // Select a row by "clicking" its link.
  const tbody = root.childNodes[0].childNodes[1].childNodes[0];
  tbody.childNodes[5].childNodes[1].childNodes[0].listeners.get("click")();
  // Swap rows 1 and 998.
  store.set(({ rows }) => {
    const copy = [...rows];
    [copy[1], copy[998]] = [copy[998], copy[1]];
    return { rows: copy };
  });
  // Remove every 7th row, insert new ones in the middle.
  store.set(({ rows }) => ({ rows: rows.filter((_, i) => i % 7 !== 3) }));
  store.set(({ rows }) => ({ rows: [...rows.slice(0, 400), ...buildData(25), ...rows.slice(400)] }));
  // Reverse, then append.
  store.set(({ rows }) => ({ rows: rows.slice().reverse() }));
  store.set(({ rows }) => ({ rows: rows.concat(buildData(50)) }));

  // Verify the DOM mirrors the virtual tree.
  const { rows } = store.get();
  if (tbody.childCount !== rows.length) throw new Error("row count mismatch");
  let check = 0, tr = tbody.firstChild;
  for (let i = 0; i < rows.length; i++, tr = tr.nextSibling) {
    const label = tr.childNodes[1].childNodes[0].textContent;
    if (label !== rows[i].label) throw new Error(`row ${i}: ${label} !== ${rows[i].label}`);
    check = (Math.imul(check, 31) + rows[i].id + label.length + (tr.attrs.class === "danger" ? 1000 : 0)) | 0;
  }
  store.set(() => ({ rows: [] }));
  if (tbody.childCount !== 0 || tbody.firstChild !== null) throw new Error("clear failed");
  unsubscribe();
  return check;
}

let checksum = 0;
for (let i = 0; i < ITER; i++) checksum = (checksum ^ runRound()) | 0;
const EXPECTED = "vdom -1067367744 create=17214 insert=22672 remove=7610 attr=12906 text=208";
const result = `vdom ${checksum} ${Object.entries(stats).map(([k, v]) => k + "=" + v).join(" ")}`;
if (result !== EXPECTED) throw new Error("vdom self-check failed: " + result);
result;
