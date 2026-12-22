// regexp.js: regexp-heavy text processing (global exec loops, replace callbacks, split, named groups, /i, /y, validation). Written for browser-go; public domain / 0BSD
"use strict";
const ITER = 5;
const LOG_LINES = 600;

let seed = 7;
function rnd(n) {
  seed = (Math.imul(seed, 1664525) + 1013904223) | 0;
  return ((seed >>> 8) % n);
}
const pick = (arr) => arr[rnd(arr.length)];

const METHODS = ["GET", "POST", "PUT", "DELETE", "PATCH"];
const PATHS = ["/", "/index.html", "/api/v1/users", "/api/v1/items/42", "/static/app.js", "/login", "/search"];
const AGENTS = ["Mozilla/5.0 (X11; Linux x86_64)", "curl/8.4.0", "Googlebot/2.1", "browser-go/0.1"];
const WORDS = ["alpha", "beta", "gamma", "delta", "Error", "warning", "timeout", "Ünïcødé", "naïve", "café"];

function makeLog() {
  const lines = [];
  for (let i = 0; i < LOG_LINES; i++) {
    const ip = `${10 + rnd(240)}.${rnd(256)}.${rnd(256)}.${rnd(256)}`;
    const ts = `2024-0${1 + rnd(9)}-${String(1 + rnd(28)).padStart(2, "0")}T${String(rnd(24)).padStart(2, "0")}:${String(rnd(60)).padStart(2, "0")}:00Z`;
    const status = pick([200, 200, 200, 301, 304, 404, 500, 503]);
    const q = rnd(3) === 0 ? `?q=${pick(WORDS)}&page=${rnd(10)}` : "";
    lines.push(`${ip} - - [${ts}] "${pick(METHODS)} ${pick(PATHS)}${q} HTTP/1.1" ${status} ${rnd(50000)} "${pick(AGENTS)}" msg="${pick(WORDS)} ${pick(WORDS)}"`);
  }
  return lines.join("\n");
}

function makeHtml() {
  let s = "<!DOCTYPE html><html><head><title>Test &amp; page</title></head><body>\n";
  for (let i = 0; i < 300; i++) {
    const tag = pick(["div", "span", "p", "a", "li", "SECTION"]);
    const cls = `c${rnd(20)} ${pick(WORDS).toLowerCase()}`;
    s += `<${tag} class="${cls}" data-id='${i}' ${rnd(2) ? "hidden" : ""}>${pick(WORDS)} &lt;${i}&gt; text</${tag}>\n`;
    if (i % 37 === 0) s += "<!-- comment " + i + " -->\n";
  }
  return s + "</body></html>";
}

function makeCss() {
  let s = "";
  for (let i = 0; i < 200; i++) {
    s += `.c${i} > ${pick(["div", "a", "span"])}:hover, #id${i} { color: #${(rnd(0xffffff)).toString(16).padStart(6, "0")}; ` +
         `margin: ${rnd(20)}px ${rnd(10)}em; width: calc(100% - ${rnd(50)}px); font-family: "Helvetica Neue", sans-serif; }\n`;
    if (i % 25 === 0) s += `@media (max-width: ${400 + i}px) { .m${i} { display: none !important; } }\n`;
  }
  return s;
}

function makeCandidates() {
  const out = [];
  const users = ["john.doe", "a", "x_y-z", "first+tag", "bad..dots", "", "ünï", "o'neil"];
  const hosts = ["example.com", "mail.example.co.uk", "localhost", "-bad.com", "sub.domain.org", "a.b", "exa_mple.com"];
  for (let i = 0; i < 400; i++) {
    out.push(`${pick(users)}@${pick(hosts)}`);
    out.push(`${pick(["http", "https", "ftp", "javascript"])}://${pick(hosts)}${rnd(2) ? ":" + rnd(65536) : ""}${pick(PATHS)}${rnd(2) ? "#frag" : ""}`);
  }
  return out;
}

function processLog(log) {
  const lineRe = /^(?<ip>\d{1,3}(?:\.\d{1,3}){3}) - - \[(?<ts>[^\]]+)\] "(?<method>[A-Z]+) (?<path>\S+) HTTP\/[\d.]+" (?<status>\d{3}) (?<bytes>\d+)/gm;
  const byStatus = new Map();
  let bytes = 0, count = 0, m;
  while ((m = lineRe.exec(log)) !== null) {
    const { status, method, path } = m.groups;
    byStatus.set(status, (byStatus.get(status) || 0) + 1);
    bytes += Number(m.groups.bytes);
    if (method === "POST" && /^\/api\//.test(path)) count++;
  }
  // Query-string extraction with a global match + split.
  let params = 0;
  for (const q of log.match(/\?[^\s"]+/g) || []) params += q.slice(1).split("&").length;
  // Case-insensitive keyword scan.
  const errors = (log.match(/\b(?:error|timeout)\b/gi) || []).length;
  // Anonymize IPs with a replace callback.
  const anon = log.replace(/\b(\d{1,3})\.(\d{1,3})\.\d{1,3}\.\d{1,3}\b/g, (all, a, b) => `${a}.${b}.x.x`);
  // Lookbehind: numbers right after a status code position.
  const sizes = anon.match(/(?<=" \d{3} )\d+/g).length;
  let statusKey = "";
  for (const k of [...byStatus.keys()].sort()) statusKey += k + ":" + byStatus.get(k) + ",";
  return { statusKey, bytes, count, params, errors, anonLen: anon.length, sizes };
}

// Tokenizer driven by a sticky regexp.
function tokenizeCss(css) {
  const tok = /\s+|\/\*[\s\S]*?\*\/|(?<str>"[^"]*")|(?<num>-?\d+(?:\.\d+)?(?<unit>px|em|%)?)|(?<hash>#[0-9a-fA-F]{3,6})|(?<ident>[\w-]+)|(?<punct>[{}():;,>.@!#+*/])/y;
  const counts = { str: 0, num: 0, hash: 0, ident: 0, punct: 0, unit: 0 };
  tok.lastIndex = 0;
  let pos = 0;
  while (pos < css.length) {
    tok.lastIndex = pos;
    const m = tok.exec(css);
    if (m === null) throw new Error("css tokenizer stuck at " + pos + ": " + css.slice(pos, pos + 10));
    const g = m.groups;
    for (const k in counts) if (g[k] !== undefined) counts[k]++;
    pos = tok.lastIndex;
  }
  const colors = css.replace(/#([0-9a-f]{2})([0-9a-f]{2})([0-9a-f]{2})\b/gi,
    (_, r, gg, b) => `rgb(${parseInt(r, 16)},${parseInt(gg, 16)},${parseInt(b, 16)})`);
  const rules = css.split(/\}\s*/).filter((s) => s.trim() !== "").length;
  return Object.values(counts).join("/") + ` rules=${rules} len=${colors.length}`;
}

function processHtml(html) {
  const tagRe = /<\/?([a-zA-Z][a-zA-Z0-9]*)((?:\s+[\w-]+(?:\s*=\s*(?:"[^"]*"|'[^']*'|[^\s>]+))?)*)\s*\/?>/g;
  const attrRe = /([\w-]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+)))?/g;
  const tags = new Map();
  let attrs = 0, m;
  while ((m = tagRe.exec(html)) !== null) {
    const name = m[1].toLowerCase();
    tags.set(name, (tags.get(name) || 0) + 1);
    let a;
    attrRe.lastIndex = 0;
    while ((a = attrRe.exec(m[2])) !== null) attrs++;
  }
  const text = html.replace(/<!--[\s\S]*?-->/g, "").replace(/<[^>]+>/g, "")
    .replace(/&(lt|gt|amp|quot);/g, (_, e) => ({ lt: "<", gt: ">", amp: "&", quot: '"' })[e]);
  const words = text.split(/\s+/).filter(Boolean);
  const sectionCount = (html.match(/<section\b/gi) || []).length;
  return `tags=${tags.size} attrs=${attrs} words=${words.length} sec=${sectionCount} text=${text.length}`;
}

function validate(cands) {
  const email = /^[A-Za-z0-9!#$%&'*+/=?^_`{|}~-]+(?:\.[A-Za-z0-9!#$%&'*+/=?^_`{|}~-]+)*@(?:[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)+[A-Za-z]{2,}$/;
  const url = /^(?<scheme>https?|ftp):\/\/(?<host>[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)*)(?::(?<port>\d{1,5}))?(?<path>\/[^\s#?]*)?(?:\?[^\s#]*)?(?:#\S*)?$/i;
  let emails = 0, urls = 0, ports = 0;
  for (const c of cands) {
    if (email.test(c)) emails++;
    const m = url.exec(c);
    if (m !== null) {
      urls++;
      if (m.groups.port !== undefined && Number(m.groups.port) < 65536) ports++;
    }
  }
  const uni = cands.join(" ").match(/\p{L}+/gu).length;
  return `emails=${emails} urls=${urls} ports=${ports} uni=${uni}`;
}

const log = makeLog(), html = makeHtml(), css = makeCss(), cands = makeCandidates();
let out = "";
for (let i = 0; i < ITER; i++) {
  const r = processLog(log);
  out = `${r.statusKey}|${r.bytes}|${r.count}|${r.params}|${r.errors}|${r.anonLen}|${r.sizes}|` +
        tokenizeCss(css) + "|" + processHtml(html) + "|" + validate(cands);
}

let h = 0;
for (let i = 0; i < out.length; i++) h = (Math.imul(h, 31) + out.charCodeAt(i)) | 0;
const EXPECTED = "regexp 1912623385 len=202";
const result = `regexp ${h} len=${out.length}`;
if (result !== EXPECTED) throw new Error("regexp self-check failed: " + result + " :: " + out);
result;
