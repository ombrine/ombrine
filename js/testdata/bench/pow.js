// pow.js: bot-challenge style proof of work (scrypt = PBKDF2-HMAC-SHA256 + Salsa20/8 ROMix, then a hashcash nonce search). Written for browser-go; public domain / 0BSD
"use strict";
const ITER = 1;
const SCRYPT_N = 256, SCRYPT_R = 8, SCRYPT_P = 1;
const PBKDF2_ROUNDS = 64;
const DIFFICULTY_BITS = 11;

// ---- SHA-256 (streaming, word oriented) ----
const ROUND = new Int32Array(64);
{
  // First 32 bits of the fractional parts of the cube roots of the first 64 primes.
  let n = 0;
  for (let c = 2; n < 64; c++) {
    let prime = true;
    for (let d = 2; d * d <= c; d++) if (c % d === 0) { prime = false; break; }
    if (!prime) continue;
    const cr = Math.cbrt(c);
    ROUND[n++] = Math.floor((cr - Math.floor(cr)) * 4294967296) | 0;
  }
}
const IV = new Int32Array([
  0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19,
]);
const rotr = (x, n) => (x >>> n) | (x << (32 - n));

class Sha256 {
  constructor() {
    this.h = IV.slice();
    this.block = new Uint8Array(64);
    this.w = new Int32Array(64);
    this.fill = 0;
    this.length = 0;
  }
  transform() {
    const w = this.w, blk = this.block, h = this.h;
    for (let i = 0; i < 16; i++) {
      w[i] = (blk[4 * i] << 24) | (blk[4 * i + 1] << 16) | (blk[4 * i + 2] << 8) | blk[4 * i + 3];
    }
    for (let i = 16; i < 64; i++) {
      const x = w[i - 15], y = w[i - 2];
      w[i] = (w[i - 16] + (rotr(x, 7) ^ rotr(x, 18) ^ (x >>> 3)) + w[i - 7] +
              (rotr(y, 17) ^ rotr(y, 19) ^ (y >>> 10))) | 0;
    }
    let [a, b, c, d, e, f, g, k] = h;
    for (let i = 0; i < 64; i++) {
      const t1 = (k + (rotr(e, 6) ^ rotr(e, 11) ^ rotr(e, 25)) + ((e & f) ^ (~e & g)) + ROUND[i] + w[i]) | 0;
      const t2 = ((rotr(a, 2) ^ rotr(a, 13) ^ rotr(a, 22)) + ((a & b) ^ (a & c) ^ (b & c))) | 0;
      k = g; g = f; f = e; e = (d + t1) | 0; d = c; c = b; b = a; a = (t1 + t2) | 0;
    }
    h[0] += a; h[1] += b; h[2] += c; h[3] += d; h[4] += e; h[5] += f; h[6] += g; h[7] += k;
  }
  update(bytes) {
    for (let i = 0; i < bytes.length; i++) {
      this.block[this.fill++] = bytes[i];
      if (this.fill === 64) { this.transform(); this.fill = 0; }
    }
    this.length += bytes.length;
    return this;
  }
  digest() {
    const bits = this.length * 8;
    const pad = new Uint8Array(((this.fill < 56 ? 56 : 120) - this.fill) + 8);
    pad[0] = 0x80;
    const n = pad.length;
    for (let i = 0; i < 4; i++) pad[n - 1 - i] = (bits >>> (8 * i)) & 255;
    pad[n - 5] = Math.floor(bits / 4294967296) & 255;
    this.update(pad);
    const out = new Uint8Array(32);
    for (let i = 0; i < 8; i++) {
      out[4 * i] = this.h[i] >>> 24; out[4 * i + 1] = this.h[i] >>> 16;
      out[4 * i + 2] = this.h[i] >>> 8; out[4 * i + 3] = this.h[i];
    }
    return out;
  }
}
const sha256 = (bytes) => new Sha256().update(bytes).digest();

function ascii(str) {
  const b = new Uint8Array(str.length);
  for (let i = 0; i < str.length; i++) b[i] = str.charCodeAt(i) & 255;
  return b;
}
const hex = (bytes) => Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");

// ---- HMAC / PBKDF2 ----
function hmacKeys(key) {
  if (key.length > 64) key = sha256(key);
  const ipad = new Uint8Array(64).fill(0x36), opad = new Uint8Array(64).fill(0x5c);
  for (let i = 0; i < key.length; i++) { ipad[i] ^= key[i]; opad[i] ^= key[i]; }
  return { ipad, opad };
}
function hmac({ ipad, opad }, msg) {
  const inner = new Sha256().update(ipad).update(msg).digest();
  return new Sha256().update(opad).update(inner).digest();
}
function pbkdf2(password, salt, rounds, dkLen) {
  const keys = hmacKeys(password);
  const out = new Uint8Array(dkLen);
  const saltBlock = new Uint8Array(salt.length + 4);
  saltBlock.set(salt);
  for (let block = 1, pos = 0; pos < dkLen; block++) {
    saltBlock[salt.length] = block >>> 24; saltBlock[salt.length + 1] = block >>> 16;
    saltBlock[salt.length + 2] = block >>> 8; saltBlock[salt.length + 3] = block;
    let u = hmac(keys, saltBlock);
    const t = u.slice();
    for (let r = 1; r < rounds; r++) {
      u = hmac(keys, u);
      for (let i = 0; i < 32; i++) t[i] ^= u[i];
    }
    const take = Math.min(32, dkLen - pos);
    out.set(t.subarray(0, take), pos);
    pos += take;
  }
  return out;
}

// ---- scrypt core ----
const X = new Int32Array(16);
function salsa8(B, off) {
  for (let i = 0; i < 16; i++) X[i] = B[off + i];
  for (let i = 0; i < 8; i += 2) {
    // Column round.
    X[4] ^= rotr(X[0] + X[12], 25); X[8] ^= rotr(X[4] + X[0], 23);
    X[12] ^= rotr(X[8] + X[4], 19); X[0] ^= rotr(X[12] + X[8], 14);
    X[9] ^= rotr(X[5] + X[1], 25); X[13] ^= rotr(X[9] + X[5], 23);
    X[1] ^= rotr(X[13] + X[9], 19); X[5] ^= rotr(X[1] + X[13], 14);
    X[14] ^= rotr(X[10] + X[6], 25); X[2] ^= rotr(X[14] + X[10], 23);
    X[6] ^= rotr(X[2] + X[14], 19); X[10] ^= rotr(X[6] + X[2], 14);
    X[3] ^= rotr(X[15] + X[11], 25); X[7] ^= rotr(X[3] + X[15], 23);
    X[11] ^= rotr(X[7] + X[3], 19); X[15] ^= rotr(X[11] + X[7], 14);
    // Row round.
    X[1] ^= rotr(X[0] + X[3], 25); X[2] ^= rotr(X[1] + X[0], 23);
    X[3] ^= rotr(X[2] + X[1], 19); X[0] ^= rotr(X[3] + X[2], 14);
    X[6] ^= rotr(X[5] + X[4], 25); X[7] ^= rotr(X[6] + X[5], 23);
    X[4] ^= rotr(X[7] + X[6], 19); X[5] ^= rotr(X[4] + X[7], 14);
    X[11] ^= rotr(X[10] + X[9], 25); X[8] ^= rotr(X[11] + X[10], 23);
    X[9] ^= rotr(X[8] + X[11], 19); X[10] ^= rotr(X[9] + X[8], 14);
    X[12] ^= rotr(X[15] + X[14], 25); X[13] ^= rotr(X[12] + X[15], 23);
    X[14] ^= rotr(X[13] + X[12], 19); X[15] ^= rotr(X[14] + X[13], 14);
  }
  for (let i = 0; i < 16; i++) B[off + i] = (B[off + i] + X[i]) | 0;
}

// B and Y hold 2r 64-byte blocks as 32-bit words.
function blockMix(B, Y, r) {
  const T = new Int32Array(16);
  T.set(B.subarray((2 * r - 1) * 16, 2 * r * 16));
  for (let i = 0; i < 2 * r; i++) {
    for (let j = 0; j < 16; j++) T[j] ^= B[i * 16 + j];
    salsa8(T, 0);
    // Even blocks go to the first half, odd ones to the second.
    Y.set(T, ((i & 1) * r + (i >> 1)) * 16);
  }
}

function roMix(bytes, N, r) {
  const words = 32 * r;
  const B = new Int32Array(words), Y = new Int32Array(words);
  const V = new Int32Array(words * N);
  for (let i = 0; i < words; i++) {
    B[i] = bytes[4 * i] | (bytes[4 * i + 1] << 8) | (bytes[4 * i + 2] << 16) | (bytes[4 * i + 3] << 24);
  }
  for (let i = 0; i < N; i++) {
    V.set(B, i * words);
    blockMix(B, Y, r);
    B.set(Y);
  }
  for (let i = 0; i < N; i++) {
    const j = B[(2 * r - 1) * 16] & (N - 1); // integerify: low word of the last block
    for (let k = 0; k < words; k++) B[k] ^= V[j * words + k];
    blockMix(B, Y, r);
    B.set(Y);
  }
  const out = new Uint8Array(words * 4);
  for (let i = 0; i < words; i++) {
    out[4 * i] = B[i]; out[4 * i + 1] = B[i] >>> 8; out[4 * i + 2] = B[i] >>> 16; out[4 * i + 3] = B[i] >>> 24;
  }
  return out;
}

function scrypt(password, salt, N, r, p, dkLen) {
  const blockLen = 128 * r;
  const B = pbkdf2(password, salt, 1, p * blockLen);
  for (let i = 0; i < p; i++) {
    B.set(roMix(B.subarray(i * blockLen, (i + 1) * blockLen), N, r), i * blockLen);
  }
  return pbkdf2(password, B, 1, dkLen);
}

// ---- hashcash ----
function leadingZeroBits(d) {
  let n = 0;
  for (let i = 0; i < d.length; i++) {
    if (d[i] === 0) { n += 8; continue; }
    return n + Math.clz32(d[i]) - 24;
  }
  return n;
}
function solve(challenge, bits) {
  for (let nonce = 0; ; nonce++) {
    const d = sha256(ascii(challenge + nonce));
    if (leadingZeroBits(d) >= bits) return { nonce, digest: hex(d) };
  }
}

// Self-tests against published vectors.
if (hex(sha256(ascii("abc"))) !== "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad") {
  throw new Error("sha256 vector failed");
}
if (hex(pbkdf2(ascii("password"), ascii("salt"), 2, 32)) !==
    "ae4d0c95af6b46d32d0adff928f06dd02a303f8ef3c251dfd6e2d85a95474c43") {
  throw new Error("pbkdf2 vector failed");
}
if (hex(scrypt(ascii(""), ascii(""), 16, 1, 1, 64)) !==
    "77d6576238657b203b19ca42c18a0497f16b4844e3074ae8dfdffa3fede21442" +
    "fcd0069ded0948f8326a753a0fc81f17e8d3e0fb2e0d3628cf35e20c38d18906") {
  throw new Error("scrypt vector failed");
}

let summary = "";
for (let it = 0; it < ITER; it++) {
  const token = pbkdf2(ascii("site-key:" + it), ascii("browser-go-salt"), PBKDF2_ROUNDS, 32);
  const key = scrypt(token, ascii("challenge-" + it), SCRYPT_N, SCRYPT_R, SCRYPT_P, 32);
  const challenge = hex(key).slice(0, 24) + ":";
  const { nonce, digest } = solve(challenge, DIFFICULTY_BITS);
  summary += `${challenge}${nonce}:${digest.slice(0, 8)};`;
}

const EXPECTED = "pow 721a4000b01e57dd56fdf74c:1694:000d5c56;";
const result = `pow ${summary}`;
if (result !== EXPECTED) throw new Error("pow self-check failed: " + result);
result;
