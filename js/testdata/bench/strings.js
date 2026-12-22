// strings.js: string building and manipulation (+= loops, templates, join, split/indexOf/slice/charCodeAt/case/replaceAll/pad, HTML table). Written for browser-go; public domain / 0BSD
"use strict";
const ITER = 30;
const ROWS = 400;

let seed = 4242;
function rnd(n) {
  seed = (Math.imul(seed, 48271) + 11) & 0x7fffffff;
  return seed % n;
}

const FIRST = ["anna", "bob", "chloé", "dmitri", "eve", "fatima", "günter", "hiro", "ingrid", "jürgen"];
const LAST = ["smith", "o'brien", "müller", "nakamura", "<script>", "garcía", "lee", "& sons", "\"quoted\"", "wójcik"];

function escapeHtml(s) {
  let out = "";
  for (let i = 0; i < s.length; i++) {
    const c = s.charCodeAt(i);
    switch (c) {
      case 38: out += "&amp;"; break;
      case 60: out += "&lt;"; break;
      case 62: out += "&gt;"; break;
      case 34: out += "&quot;"; break;
      case 39: out += "&#39;"; break;
      default: out += s[i];
    }
  }
  return out;
}

const capitalize = (w) => w.charAt(0).toUpperCase() + w.slice(1);

function makeRecords() {
  const recs = [];
  for (let i = 0; i < ROWS; i++) {
    recs.push({
      id: i,
      first: FIRST[rnd(FIRST.length)],
      last: LAST[rnd(LAST.length)],
      amount: rnd(1000000) / 100,
      qty: rnd(500),
      code: "SKU-" + rnd(100000).toString(36).toUpperCase().padStart(4, "0"),
    });
  }
  return recs;
}

// Table via += concatenation.
function tableConcat(recs) {
  let html = "<table class=\"data\">\n<thead><tr><th>#</th><th>Name</th><th>Code</th><th>Qty</th><th>Amount</th></tr></thead>\n<tbody>\n";
  for (const r of recs) {
    html += "<tr class=\"" + (r.id % 2 ? "odd" : "even") + "\">";
    html += "<td>" + r.id + "</td>";
    html += "<td>" + escapeHtml(capitalize(r.first) + " " + capitalize(r.last)) + "</td>";
    html += "<td>" + r.code + "</td>";
    html += "<td align=right>" + String(r.qty).padStart(5, " ") + "</td>";
    html += "<td>" + r.amount.toFixed(2) + "</td></tr>\n";
  }
  return html + "</tbody>\n</table>";
}

// Same table via template literals and Array.join.
function tableTemplate(recs) {
  const rows = recs.map((r) => `<tr class="${r.id % 2 ? "odd" : "even"}"><td>${r.id}</td><td>${escapeHtml(`${capitalize(r.first)} ${capitalize(r.last)}`)}</td><td>${r.code}</td><td align=right>${`${r.qty}`.padStart(5, " ")}</td><td>${r.amount.toFixed(2)}</td></tr>`);
  return [
    `<table class="data">`,
    `<thead><tr>${["#", "Name", "Code", "Qty", "Amount"].map((h) => `<th>${h}</th>`).join("")}</tr></thead>`,
    `<tbody>`,
    rows.join("\n"),
    `</tbody>`,
    `</table>`,
  ].join("\n");
}

// Parse the table back with indexOf/slice scanning.
function scanCells(html) {
  let pos = 0, cells = 0, digits = 0;
  for (;;) {
    const start = html.indexOf("<td", pos);
    if (start < 0) break;
    const open = html.indexOf(">", start) + 1;
    const close = html.indexOf("</td>", open);
    const cell = html.slice(open, close).trim();
    cells++;
    for (let i = 0; i < cell.length; i++) {
      const c = cell.charCodeAt(i);
      if (c >= 48 && c <= 57) digits++;
    }
    pos = close + 5;
  }
  return cells * 1000 + digits;
}

function csvRoundTrip(recs) {
  const lines = recs.map((r) => [r.id, r.first, r.last.replaceAll('"', '""'), r.code, r.qty, r.amount].join(";"));
  const csv = lines.join("\r\n");
  let total = 0;
  for (const line of csv.split("\r\n")) {
    const f = line.split(";");
    total += Number(f[4]) + parseFloat(f[5]) + f[1].length + f[2].lastIndexOf("e");
  }
  return Math.round(total * 100);
}

function wordStats(text) {
  const freq = new Map();
  for (const w of text.toLowerCase().split(/[^a-zà-ÿ']+/)) {
    if (w.length < 3) continue;
    freq.set(w, (freq.get(w) || 0) + 1);
  }
  const top = [...freq].sort((a, b) => b[1] - a[1] || (a[0] < b[0] ? -1 : 1)).slice(0, 5);
  return top.map(([w, n]) => `${w}=${n}`).join(",");
}

function misc(i) {
  let s = "";
  for (let k = 0; k < 200; k++) s += String.fromCharCode(97 + ((k * 7 + i) % 26));
  const rev = s.split("").reverse().join("");
  const up = s.toUpperCase();
  const rep = s.replaceAll("a", "[A]").replace(/b/g, "<b>");
  const padded = String(i).padStart(8, "0") + "|" + "x".padEnd(6, "-=") + "|" + "abc".repeat(4);
  const parts = `${rev.slice(10, 20)}${up.substring(30, 25)}${s[s.length - 1]}${rep.length}${padded}`;
  const trimmed = "  \t" + parts + "\n ";
  const cps = [..."héllo wörld 😀 ✓"].map((c) => c.codePointAt(0)).reduce((a, b) => a + b, 0);
  return trimmed.trim().length * 31 + cps + (s.includes("xyz") ? 1 : 0) + (s.startsWith("a") ? 2 : 0) +
         s.localeCompare(rev) + up.search(/QX/);
}

const recs = makeRecords();
let acc = 0, a = "", b = "";
for (let it = 0; it < ITER; it++) {
  a = tableConcat(recs);
  b = tableTemplate(recs);
  if (a.replace(/\n/g, "") !== b.replace(/\n/g, "")) throw new Error("tables differ");
  acc = (acc + scanCells(a) + csvRoundTrip(recs)) | 0;
  for (let i = 0; i < 20; i++) acc = (acc + misc(i + it)) | 0;
}
const stats = wordStats(a.replace(/<[^>]*>/g, " "));
let h = 0;
for (let i = 0; i < b.length; i += 3) h = (Math.imul(h, 33) ^ b.charCodeAt(i)) | 0;

const EXPECTED = "strings len=46735 acc=1946148906 h=199917210 top=sku=400,quot=64,müller=56,eve=49,fatima=49";
const result = `strings len=${a.length} acc=${acc} h=${h} top=${stats}`;
if (result !== EXPECTED) throw new Error("strings self-check failed: " + result);
result;
