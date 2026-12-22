// json.js: JSON.parse/JSON.stringify of a ~200 KB synthetic API response, with reviver, replacer and indentation. Written for browser-go; public domain / 0BSD
"use strict";
const ITER = 5;
const USERS = 160;

let seed = 99;
function rnd(n) {
  seed = (Math.imul(seed ^ (seed >>> 15), 0x2c1b3c6d) + 0x297a2d39) | 0;
  return (seed >>> 0) % n;
}
const pick = (a) => a[rnd(a.length)];

const NAMES = ["Zoë", "Ada", "Grace", "Linus", "Ærøskøbing", "Łukasz", "José", "Søren", "Иван", "李雷", "さくら", "محمد"];
const TAGS = ["admin", "beta", "🚀 launch", "tab\tsep", "quote\"d", "back\\slash", "new\nline", "\u2028sep", "\u0001ctl"];
const LOREM = "Lorem ipsum dolor sit amet, consectetur adipiscing elit, sed do eiusmod tempor incididunt ut labore".split(" ");

function sentence(n) {
  const w = [];
  for (let i = 0; i < n; i++) w.push(pick(LOREM));
  return w.join(" ");
}

function makeResponse() {
  const users = [];
  for (let i = 0; i < USERS; i++) {
    const posts = [];
    for (let j = 0, np = rnd(6); j < np; j++) {
      posts.push({
        id: i * 100 + j,
        title: sentence(4 + rnd(5)),
        body: sentence(15 + rnd(20)),
        score: rnd(100000) / 100,
        ratio: rnd(1000) / 7,
        tags: Array.from({ length: rnd(4) }, () => pick(TAGS)),
        published: rnd(2) === 0,
        editedAt: rnd(3) === 0 ? null : `2024-${String(1 + rnd(12)).padStart(2, "0")}-${String(1 + rnd(28)).padStart(2, "0")}T12:00:00.000Z`,
      });
    }
    users.push({
      id: i,
      uuid: Array.from({ length: 4 }, () => rnd(0x10000).toString(16).padStart(4, "0")).join("-"),
      name: `${pick(NAMES)} ${pick(NAMES)}`,
      email: `user${i}@example.com`,
      active: i % 3 !== 0,
      balance: (rnd(2000000) - 1000000) / 100,
      big: rnd(1000) * 1e21,
      tiny: rnd(1000) * 1e-9,
      location: { lat: rnd(180000) / 1000 - 90, lng: rnd(360000) / 1000 - 180, city: pick(NAMES) },
      roles: rnd(4) === 0 ? ["admin", "user"] : ["user"],
      prefs: { theme: pick(["dark", "light", "système"]), notifications: { email: rnd(2) === 1, push: rnd(2) === 1 } },
      posts,
      emptyObj: {},
      emptyArr: [],
    });
  }
  return {
    status: "ok",
    version: "2.3.1",
    page: { offset: 0, limit: USERS, total: USERS * 7 },
    meta: { generated: "2024-06-01T00:00:00Z", note: "unicode: \u00e9\u4e2d\ud83d\ude00 / escapes: \"\\\b\f\n\r\t" },
    data: users,
  };
}

function hashString(s) {
  let h = 0x811c9dc5;
  for (let i = 0; i < s.length; i++) h = Math.imul(h ^ s.charCodeAt(i), 16777619);
  return h >>> 0;
}

function walk(v) {
  if (Array.isArray(v)) return v.reduce((n, x) => n + walk(x), 1);
  if (v !== null && typeof v === "object") {
    let n = 1;
    for (const k of Object.keys(v)) n += k.length + walk(v[k]);
    return n;
  }
  return typeof v === "string" ? v.length : 1;
}

const response = makeResponse();
let compactLen = 0, prettyLen = 0, hashes = 0, nodes = 0, revived = 0, replaced = 0;
for (let it = 0; it < ITER; it++) {
  const text = JSON.stringify(response);
  compactLen = text.length;
  const parsed = JSON.parse(text);
  nodes = walk(parsed);

  // Reviver: turn ISO dates into epoch-like numbers, count scores.
  const isoRe = /^(\d{4})-(\d{2})-(\d{2})T/;
  let dates = 0;
  const withDates = JSON.parse(text, function (key, value) {
    if (typeof value === "string") {
      const m = isoRe.exec(value);
      if (m !== null) { dates++; return (+m[1] * 12 + +m[2]) * 31 + +m[3]; }
    }
    if (key === "emptyObj") return undefined; // deleted
    return value;
  });
  revived = dates + withDates.data.reduce((s, u) => s + u.posts.reduce((t, p) => t + (p.editedAt || 0), 0), 0);
  if ("emptyObj" in withDates.data[0]) throw new Error("reviver did not delete");

  // Replacer function: drop bodies, round floats, uppercase names.
  const slim = JSON.stringify(parsed, (key, value) => {
    if (key === "body") return undefined;
    if (key === "name" && typeof value === "string") return value.toUpperCase();
    if (typeof value === "number" && !Number.isInteger(value)) return Math.round(value * 10) / 10;
    return value;
  });
  replaced = slim.length;

  // Array replacer (property allow-list) with indentation.
  const pretty = JSON.stringify(parsed.data.slice(0, 40), ["id", "name", "posts", "title", "tags", "location", "city"], 2);
  prettyLen = pretty.length;
  const tabbed = JSON.stringify(parsed.meta, null, "\t");

  hashes = (hashString(text) ^ hashString(slim) ^ hashString(pretty) ^ hashString(tabbed)) >>> 0;
  if (JSON.stringify(JSON.parse(pretty)) !== JSON.stringify(JSON.parse(pretty, (k, v) => v))) {
    throw new Error("round trip mismatch");
  }
}

// Edge cases that must serialize identically everywhere.
const edge = JSON.stringify({
  a: [NaN, Infinity, -0, 1e21, 1.5e-7, 123456789012345680000, 0.1 + 0.2],
  b: "\ud800 lone \udfff",
  c: undefined,
  d: () => 1,
  e: new Date(0),
  f: { toJSON() { return "custom"; } },
  g: [undefined, function () {}],
});
const EXPECTED = "json c=197384 p=18433 s=118407 n=142396 r=208619480 h=929006257 e=4198677372";
const result = `json c=${compactLen} p=${prettyLen} s=${replaced} n=${nodes} r=${revived} h=${hashes} e=${hashString(edge)}`;
if (result !== EXPECTED) throw new Error("json self-check failed: " + result + " :: " + edge);
result;
