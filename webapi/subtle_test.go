package webapi_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"browser/webapi/webapitest"
)

// cryptoPrelude defines helpers for the Web Crypto tests.
const cryptoPrelude = `
var S = crypto.subtle;
var hex = b => Array.from(b instanceof ArrayBuffer ? new Uint8Array(b) : new Uint8Array(b.buffer, b.byteOffset, b.byteLength)).map(x => x.toString(16).padStart(2, '0')).join('');
var unhex = s => new Uint8Array((s.match(/../g) || []).map(x => parseInt(x, 16)));
var utf8 = s => new TextEncoder().encode(s);
var b64u = s => btoa(String.fromCharCode(...unhex(s))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
var en = p => p.then(() => 'ok', e => e.name);
`

func newCryptoEnv(t *testing.T, url string) *webapitest.Env {
	t.Helper()
	e := webapitest.New(t, "<!doctype html><html><body></body></html>", webapitest.Options{URL: url})
	if strings.HasPrefix(url, "https:") || strings.Contains(url, "localhost") {
		e.Eval(cryptoPrelude)
	}
	return e
}

var cryptoSeq int

// asyncEval runs body inside an async function and returns String() of
// its result, or "ERR:<name>" if it throws.
func asyncEval(t *testing.T, e *webapitest.Env, body string) string {
	t.Helper()
	cryptoSeq++
	v := fmt.Sprintf("__cr%d", cryptoSeq)
	e.Eval(fmt.Sprintf(`window.%[1]s = undefined; (async () => { %[2]s })().then(v => { window.%[1]s = String(v); }, err => { window.%[1]s = 'ERR:' + (err && err.name); });`, v, body))
	if !e.WaitJS(60*time.Second, "window."+v+" !== undefined") {
		t.Fatalf("timeout: %s", body)
	}
	return e.String("window." + v)
}

// asyncCheck runs body/want pairs with asyncEval.
func asyncCheck(t *testing.T, e *webapitest.Env, pairs ...string) {
	t.Helper()
	for i := 0; i+1 < len(pairs); i += 2 {
		if got := asyncEval(t, e, pairs[i]); got != pairs[i+1] {
			t.Errorf("%s\n got: %q\nwant: %q", pairs[i], got, pairs[i+1])
		}
	}
}

func TestSubtleSecureContext(t *testing.T) {
	e := newCryptoEnv(t, "http://example.com/")
	check(t, e,
		`typeof crypto.subtle + ',' + ('subtle' in crypto) + ',' + typeof SubtleCrypto + ',' + typeof CryptoKey`, "undefined,false,undefined,undefined",
		`isSecureContext`, "false",
		`crypto.getRandomValues(new Uint8Array(4)).length`, "4",
	)
	for _, u := range []string{"https://example.com/", "http://localhost:8080/", "http://127.0.0.1/", "file:///tmp/x.html"} {
		e := newCryptoEnv(t, u)
		check(t, e,
			`typeof crypto.subtle + ',' + (crypto.subtle instanceof SubtleCrypto) + ',' + (crypto.subtle === crypto.subtle) + ',' + typeof CryptoKey`, "object,true,true,function",
		)
	}
}

func TestSubtleInterfaces(t *testing.T) {
	e := newCryptoEnv(t, "https://example.test/")
	check(t, e,
		`Object.getOwnPropertyNames(SubtleCrypto.prototype).sort().join()`, "constructor,decapsulateBits,decapsulateKey,decrypt,deriveBits,deriveKey,digest,encapsulateBits,encapsulateKey,encrypt,exportKey,generateKey,getPublicKey,importKey,sign,unwrapKey,verify,wrapKey",
		`[Object.getOwnPropertyDescriptor(SubtleCrypto.prototype, 'encrypt').enumerable, Object.getOwnPropertyDescriptor(SubtleCrypto, 'supports').enumerable, typeof SubtleCrypto.supports].join()`, "true,true,function",
		`[S.encrypt.length,S.decrypt.length,S.sign.length,S.verify.length,S.digest.length,S.generateKey.length,S.deriveKey.length,S.deriveBits.length,S.importKey.length,S.exportKey.length,S.wrapKey.length,S.unwrapKey.length].join()`, "3,3,3,4,2,3,5,2,5,2,4,7",
		`try { new CryptoKey(); 'no' } catch (e) { e.name }`, "TypeError",
		`try { new SubtleCrypto(); 'no' } catch (e) { e.name }`, "TypeError",
		`Object.prototype.toString.call(S)`, "[object SubtleCrypto]",
		`var isP = p => { p.catch(() => {}); return p instanceof Promise }; isP(S.digest.call({}, 'SHA-1', new Uint8Array(1)))`, "true",
		`isP(S.digest())`, "true",
	)
	asyncCheck(t, e,
		`return en(S.digest.call({}, 'SHA-1', new Uint8Array(1)))`, "TypeError",
		`const k = await S.generateKey({name: 'AES-GCM', length: 128}, true, ['encrypt']); return Object.prototype.toString.call(k) + ':' + k.type + ':' + k.extractable`, "[object CryptoKey]:secret:true",
		`const k = await S.generateKey({name: 'AES-GCM', length: 128}, true, ['encrypt']); return [k.algorithm === k.algorithm, k.usages === k.usages, JSON.stringify(k.algorithm)].join()`, `true,true,{"name":"AES-GCM","length":128}`,
		`const g = Object.getOwnPropertyDescriptor(CryptoKey.prototype, 'type').get; try { g.call({}); return 'no' } catch (e) { return e.name }`, "TypeError",
	)
	noErrors(t, e)
}

func TestSubtleDigest(t *testing.T) {
	e := newCryptoEnv(t, "https://example.test/")
	asyncCheck(t, e,
		`return hex(await S.digest('SHA-1', utf8('abc')))`, "a9993e364706816aba3e25717850c26c9cd0d89d",
		`return hex(await S.digest('sha-1', new Uint8Array(0)))`, "da39a3ee5e6b4b0d3255bfef95601890afd80709",
		`return hex(await S.digest({name: 'SHA-256'}, utf8('abc')))`, "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
		`return hex(await S.digest('SHA-256', new ArrayBuffer(0)))`, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		`return hex(await S.digest('SHA-384', utf8('abc')))`, "cb00753f45a35e8bb5a03d699ac65007272c32ab0eded1631a8b605a43ff5bed8086072ba1e7cc2358baeca134c825a7",
		`return hex(await S.digest('SHA-384', new Uint8Array(0)))`, "38b060a751ac96384cd9327eb1b1e36a21fdb71114be07434c0cc7bf63f6e1da274edebfe76f65fbd51ad2f14898b95b",
		`return hex(await S.digest('SHA-512', utf8('abc')))`, "ddaf35a193617abacc417349ae20413112e6fa4e89a97ea20a9eeee64b55d39a2192992a274fc1a836ba3c23a3feebbd454d4423643ce80e2a9ac94fa54ca49f",
		`return hex(await S.digest('SHA-512', new Uint8Array(0)))`, "cf83e1357eefb8bdf1542850d66d8007d620e4050b5715dc83f4a921d36ce9ce47d0d13c5d85f2b0ff8318d2877eec2f63b931bd47417a81a538327af927da3e",
		// a view: only its bytes; the copy is taken at call time
		`const b = utf8('xabcx'); const p = S.digest('SHA-1', b.subarray(1, 4)); b.fill(0); return hex(await p)`, "a9993e364706816aba3e25717850c26c9cd0d89d",
		`return hex(await S.digest('SHA-1', new DataView(utf8('abc').buffer)))`, "a9993e364706816aba3e25717850c26c9cd0d89d",
		`return en(S.digest('SHA-224', new Uint8Array(1)))`, "NotSupportedError",
		`return en(S.digest('HMAC', new Uint8Array(1)))`, "NotSupportedError",
		`return en(S.digest({}, new Uint8Array(1)))`, "TypeError",
		`return en(S.digest('SHA-1'))`, "TypeError",
		`return en(S.digest('SHA-1', 'abc'))`, "TypeError",
		`return en(S.digest('SHA-1', [1, 2]))`, "TypeError",
	)
	noErrors(t, e)
}

func TestSubtleHMAC(t *testing.T) {
	e := newCryptoEnv(t, "https://example.test/")
	k1 := strings.Repeat("0b", 20)
	asyncCheck(t, e,
		// RFC 4231 test cases 1 and 2
		`const k = await S.importKey('raw', unhex('`+k1+`'), {name: 'HMAC', hash: 'SHA-256'}, false, ['sign']); return hex(await S.sign('HMAC', k, utf8('Hi There')))`, "b0344c61d8db38535ca8afceaf0bf12b881dc200c9833da726e9376c2e32cff7",
		`const k = await S.importKey('raw', unhex('`+k1+`'), {name: 'hmac', hash: {name: 'sha-384'}}, false, ['sign']); return hex(await S.sign({name: 'HMAC'}, k, utf8('Hi There')))`, "afd03944d84895626b0825f4ab46907f15f9dadbe4101ec682aa034c7cebc59cfaea9ea9076ede7f4af152e8b2fa9cb6",
		`const k = await S.importKey('raw', unhex('`+k1+`'), {name: 'HMAC', hash: 'SHA-512'}, false, ['sign']); return hex(await S.sign('HMAC', k, utf8('Hi There')))`, "87aa7cdea5ef619d4ff0b4241a1d6cb02379f4e2ce4ec2787ad0b30545e17cdedaa833b7d6b8a702038b274eaea3f4e4be9d914eeb61f1702e696c203a126854",
		`const k = await S.importKey('raw', utf8('Jefe'), {name: 'HMAC', hash: 'SHA-256'}, false, ['sign', 'verify']); const s = await S.sign('HMAC', k, utf8('what do ya want for nothing?')); return hex(s) + ':' + await S.verify('HMAC', k, s, utf8('what do ya want for nothing?')) + ':' + await S.verify('HMAC', k, s, utf8('x'))`, "5bdcc146bf60754e6a042426089575c75a003f089d2739839dec58b964ec3843:true:false",
		`const k = await S.importKey('raw', utf8('Jefe'), {name: 'HMAC', hash: 'SHA-256'}, true, ['verify', 'sign', 'sign']); return k.usages.join() + ':' + JSON.stringify(k.algorithm)`, `sign,verify:{"name":"HMAC","hash":{"name":"SHA-256"},"length":32}`,
		`const k = await S.importKey('raw', utf8('Jefe'), {name: 'HMAC', hash: 'SHA-256'}, true, ['sign']); return JSON.stringify(await S.exportKey('jwk', k))`, `{"alg":"HS256","ext":true,"k":"SmVmZQ","key_ops":["sign"],"kty":"oct"}`,
		`const k = await S.importKey('jwk', {kty: 'oct', k: 'SmVmZQ', alg: 'HS1'}, {name: 'HMAC', hash: 'SHA-1'}, true, ['sign']); return hex(await S.exportKey('raw', k))`, "4a656665",
		`const k = await S.generateKey({name: 'HMAC', hash: 'SHA-384'}, true, ['sign']); return k.algorithm.length + ':' + (await S.exportKey('raw', k)).byteLength`, "1024:128",
		`const k = await S.generateKey({name: 'HMAC', hash: 'SHA-1', length: 160}, true, ['sign']); return k.algorithm.length + ':' + (await S.exportKey('raw', k)).byteLength`, "160:20",
		`return en(S.generateKey({name: 'HMAC', hash: 'SHA-1', length: 0}, true, ['sign']))`, "OperationError",
		`return en(S.generateKey({name: 'HMAC'}, true, ['sign']))`, "TypeError",
		`return en(S.generateKey({name: 'HMAC', hash: 'SHA-1'}, true, ['encrypt']))`, "SyntaxError",
		`return en(S.generateKey({name: 'HMAC', hash: 'SHA-1'}, true, []))`, "SyntaxError",
		`return en(S.importKey('raw', new Uint8Array(0), {name: 'HMAC', hash: 'SHA-256'}, true, ['sign']))`, "DataError",
		`return en(S.importKey('raw', new Uint8Array(4), {name: 'HMAC', hash: 'SHA-256', length: 24}, true, ['sign']))`, "DataError",
		`return en(S.importKey('raw', new Uint8Array(4), {name: 'HMAC', hash: 'SHA-256', length: 33}, true, ['sign']))`, "DataError",
		`return (await S.importKey('raw', new Uint8Array(4), {name: 'HMAC', hash: 'SHA-256', length: 25}, true, ['sign'])).algorithm.length`, "25",
		`return en(S.importKey('jwk', {kty: 'oct', k: 'SmVmZQ', alg: 'HS256'}, {name: 'HMAC', hash: 'SHA-1'}, true, ['sign']))`, "DataError",
		`return en(S.importKey('spki', new Uint8Array(4), {name: 'HMAC', hash: 'SHA-1'}, true, ['sign']))`, "NotSupportedError",
		`const k = await S.importKey('raw', utf8('Jefe'), {name: 'HMAC', hash: 'SHA-256'}, false, ['sign']); return en(S.verify('HMAC', k, new Uint8Array(32), new Uint8Array(1)))`, "InvalidAccessError",
		`const k = await S.importKey('raw', utf8('Jefe'), {name: 'HMAC', hash: 'SHA-256'}, false, ['sign']); return en(S.exportKey('raw', k))`, "InvalidAccessError",
	)
	noErrors(t, e)
}

func TestSubtleAES(t *testing.T) {
	e := newCryptoEnv(t, "https://example.test/")
	gcmK := "feffe9928665731c6d6a8f9467308308"
	gcmP := "d9313225f88406e5a55909c5aff5269a86a7a9531534f7da2e4c303d8a318a721c3c0c95956809532fcf0e2449a6b525b16aedf5aa0de657ba637b39"
	gcmA := "feedfacedeadbeeffeedfacedeadbeefabaddad2"
	asyncCheck(t, e,
		// GCM spec test cases 2, 4 and 5 (8-byte IV)
		`const k = await S.importKey('raw', new Uint8Array(16), 'AES-GCM', false, ['encrypt']); return hex(await S.encrypt({name: 'AES-GCM', iv: new Uint8Array(12)}, k, new Uint8Array(16)))`, "0388dace60b6a392f328c2b971b2fe78ab6e47d42cec13bdf53a67b21257bddf",
		`const k = await S.importKey('raw', unhex('`+gcmK+`'), 'aes-gcm', false, ['encrypt', 'decrypt']); const c = await S.encrypt({name: 'AES-GCM', iv: unhex('cafebabefacedbaddecaf888'), additionalData: unhex('`+gcmA+`')}, k, unhex('`+gcmP+`')); return hex(c) + ':' + (hex(await S.decrypt({name: 'AES-GCM', iv: unhex('cafebabefacedbaddecaf888'), additionalData: unhex('`+gcmA+`')}, k, c)) === '`+gcmP+`')`,
		"42831ec2217774244b7221b784d0d49ce3aa212f2c02a4e035c17e2329aca12e21d514b25466931c7d8f6a5aac84aa051ba30b396a0aac973d58e0915bc94fbc3221a5db94fae95ae7121a47:true",
		`const k = await S.importKey('raw', unhex('`+gcmK+`'), 'AES-GCM', false, ['encrypt']); return hex(await S.encrypt({name: 'AES-GCM', iv: unhex('cafebabefacedbad'), additionalData: unhex('`+gcmA+`')}, k, unhex('`+gcmP+`')))`,
		"61353b4c2806934a777ff51fa22a4755699b2a714fcdc6f83766e5f97b6c742373806900e49f24b22b097544d4896b424989b5e1ebac0f07c23f45983612d2e79e3b0785561be14aaca2fccb",
		// truncated tags
		`const k = await S.importKey('raw', new Uint8Array(16), 'AES-GCM', false, ['encrypt', 'decrypt']); const p = {name: 'AES-GCM', iv: new Uint8Array(12), tagLength: 32}; const c = await S.encrypt(p, k, new Uint8Array(16)); const d = await S.decrypt(p, k, c); return hex(await S.encrypt(p, k, new Uint8Array(16))) + ':' + hex(d) + ':' + await en(S.decrypt(p, k, (() => { const x = new Uint8Array(c); x[19] ^= 1; return x })()))`,
		"0388dace60b6a392f328c2b971b2fe78ab6e47d4:00000000000000000000000000000000:OperationError",
		`const k = await S.importKey('raw', new Uint8Array(16), 'AES-GCM', false, ['encrypt', 'decrypt']); const p = {name: 'AES-GCM', iv: new Uint8Array(12), tagLength: 96}; return hex(await S.encrypt(p, k, new Uint8Array(0)))`, "58e2fccefa7e3061367f1d57",
		`const k = await S.importKey('raw', new Uint8Array(16), 'AES-GCM', false, ['encrypt', 'decrypt']); return [await en(S.encrypt({name: 'AES-GCM', iv: new Uint8Array(12), tagLength: 33}, k, new Uint8Array(1))), await en(S.encrypt({name: 'AES-GCM', iv: new Uint8Array(12), tagLength: 256}, k, new Uint8Array(1))), await en(S.encrypt({name: 'AES-GCM'}, k, new Uint8Array(1))), await en(S.decrypt({name: 'AES-GCM', iv: new Uint8Array(12)}, k, new Uint8Array(15))), await en(S.decrypt({name: 'AES-GCM', iv: new Uint8Array(12)}, k, new Uint8Array(16)))].join()`,
		"OperationError,TypeError,TypeError,OperationError,OperationError",
		// SP 800-38A F.2.1 (plus the PKCS#7 block) and F.5.1
		`const k = await S.importKey('raw', unhex('2b7e151628aed2a6abf7158809cf4f3c'), 'AES-CBC', false, ['encrypt', 'decrypt']); const p = {name: 'AES-CBC', iv: unhex('000102030405060708090a0b0c0d0e0f')}; const c = await S.encrypt(p, k, unhex('6bc1bee22e409f96e93d7e117393172a')); return hex(c).slice(0, 32) + ':' + c.byteLength + ':' + hex(await S.decrypt(p, k, c))`,
		"7649abac8119b246cee98e9b12e9197d:32:6bc1bee22e409f96e93d7e117393172a",
		`const k = await S.importKey('raw', new Uint8Array(16), 'AES-CBC', false, ['encrypt', 'decrypt']); return [await en(S.decrypt({name: 'AES-CBC', iv: new Uint8Array(16)}, k, new Uint8Array(16))), await en(S.encrypt({name: 'AES-CBC', iv: new Uint8Array(8)}, k, new Uint8Array(1))), await en(S.decrypt({name: 'AES-CBC', iv: new Uint8Array(16)}, k, new Uint8Array(17))), (await S.decrypt({name: 'AES-CBC', iv: new Uint8Array(16)}, k, await S.encrypt({name: 'AES-CBC', iv: new Uint8Array(16)}, k, new Uint8Array(0)))).byteLength].join()`,
		"OperationError,OperationError,OperationError,0",
		`const k = await S.importKey('raw', unhex('2b7e151628aed2a6abf7158809cf4f3c'), 'AES-CTR', false, ['encrypt', 'decrypt']); const pt = unhex('6bc1bee22e409f96e93d7e117393172aae2d8a571e03ac9c9eb76fac45af8e51'); const r = []; for (const len of [128, 64, 16]) r.push(hex(await S.encrypt({name: 'AES-CTR', counter: unhex('f0f1f2f3f4f5f6f7f8f9fafbfcfdfeff'), length: len}, k, pt))); return r.join(':')`,
		"874d6191b620e3261bef6864990db6ce9806f66b7970fdff8617187bb9fffdff:874d6191b620e3261bef6864990db6ce9806f66b7970fdff8617187bb9fffdff:874d6191b620e3261bef6864990db6ce9806f66b7970fdff8617187bb9fffdff",
		// counter wrap with length 1 (two counter values), and overflow
		`const k = await S.importKey('raw', new Uint8Array(16), 'AES-CTR', false, ['encrypt']); const a = hex(await S.encrypt({name: 'AES-CTR', counter: new Uint8Array(16).fill(255), length: 1}, k, new Uint8Array(32))); const c = new Uint8Array(16).fill(255); c[15] = 254; const b = hex(await S.encrypt({name: 'AES-CTR', counter: c, length: 1}, k, new Uint8Array(32))); return (a.slice(0, 32) === b.slice(32)) + ':' + (a.slice(32) === b.slice(0, 32)) + ':' + await en(S.encrypt({name: 'AES-CTR', counter: c, length: 1}, k, new Uint8Array(33))) + ':' + await en(S.encrypt({name: 'AES-CTR', counter: c, length: 0}, k, new Uint8Array(1))) + ':' + await en(S.encrypt({name: 'AES-CTR', counter: c, length: 129}, k, new Uint8Array(1))) + ':' + await en(S.encrypt({name: 'AES-CTR', counter: c, length: 256}, k, new Uint8Array(1)))`,
		"true:true:DataError:OperationError:OperationError:TypeError",
		// AES-KW, RFC 3394 4.1 and 4.6
		`const kek = await S.importKey('raw', unhex('000102030405060708090a0b0c0d0e0f'), 'AES-KW', false, ['wrapKey', 'unwrapKey']); const k = await S.importKey('raw', unhex('00112233445566778899aabbccddeeff'), 'AES-CBC', true, ['encrypt']); const w = await S.wrapKey('raw', k, kek, 'AES-KW'); const u = await S.unwrapKey('raw', w, kek, 'AES-KW', 'AES-CBC', true, ['decrypt']); return hex(w) + ':' + hex(await S.exportKey('raw', u)) + ':' + u.usages`,
		"1fa68b0a8112b447aef34bd8fb5a7b829d3e862371d2cfe5:00112233445566778899aabbccddeeff:decrypt",
		`const kek = await S.importKey('raw', unhex('000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f'), 'AES-KW', false, ['wrapKey', 'unwrapKey']); const k = await S.importKey('raw', unhex('00112233445566778899aabbccddeeff000102030405060708090a0b0c0d0e0f'), 'AES-GCM', true, ['encrypt']); const w = await S.wrapKey('raw', k, kek, {name: 'aes-kw'}); const bad = new Uint8Array(w).slice(); bad[3] ^= 1; return hex(w) + ':' + await en(S.unwrapKey('raw', bad, kek, 'AES-KW', 'AES-GCM', true, ['decrypt']))`,
		"28c9f404c4b810f4cbccb35cfb87f8263f5786e2d80ed326cbc7f0e71a99f43bfb988b9b7a02dd21:OperationError",
		`const kek = await S.importKey('raw', new Uint8Array(16), 'AES-KW', false, ['wrapKey', 'unwrapKey']); const k = await S.importKey('raw', new Uint8Array(20), {name: 'HMAC', hash: 'SHA-1'}, true, ['sign']); return [await en(S.wrapKey('raw', k, kek, 'AES-KW')), await en(S.encrypt('AES-KW', kek, new Uint8Array(16))), await en(S.unwrapKey('raw', new Uint8Array(16), kek, 'AES-KW', 'AES-GCM', true, ['decrypt']))].join()`,
		"DataError,NotSupportedError,OperationError",
		// generate/import/export
		`const r = []; for (const n of [128, 256]) { const k = await S.generateKey({name: 'AES-CBC', length: n}, true, ['encrypt']); r.push((await S.exportKey('raw', k)).byteLength + '/' + k.algorithm.length); } return r.join()`, "16/128,32/256",
		// 192-bit keys work (the spec and WPT; Chromium refuses them)
		`return [await en(S.generateKey({name: 'AES-CBC', length: 192}, true, ['encrypt'])), await en(S.importKey('raw', new Uint8Array(24), 'AES-CBC', true, ['encrypt'])), await en(S.importKey('jwk', {kty: 'oct', k: 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA'}, 'AES-CBC', true, ['encrypt']))].join()`, "ok,ok,ok",
		// FIPS 197 / SP 800-38A F.2.3 (AES-192-CBC, first block; PKCS#7 adds a second)
		`const k = await S.importKey('raw', unhex('8e73b0f7da0e6452c810f32b809079e562f8ead2522c6b7b'), 'AES-CBC', false, ['encrypt']); return hex(await S.encrypt({name: 'AES-CBC', iv: unhex('000102030405060708090a0b0c0d0e0f')}, k, unhex('6bc1bee22e409f96e93d7e117393172a'))).slice(0, 32)`, "4f021db243bc633d7178183a9fa071e8",
		`return [await en(S.generateKey({name: 'AES-CBC', length: 64}, true, ['encrypt'])), await en(S.generateKey({name: 'AES-CBC'}, true, ['encrypt'])), await en(S.generateKey({name: 'AES-CBC', length: 128}, true, ['sign'])), await en(S.generateKey({name: 'AES-KW', length: 128}, true, ['encrypt'])), await en(S.generateKey({name: 'AES-CBC', length: 128}, true, [])), await en(S.generateKey({name: 'AES-CBC', length: 128}, true, ['foo'])), await en(S.generateKey({name: 'AES-CBC', length: 128}, true, 'encrypt'))].join()`,
		"OperationError,TypeError,SyntaxError,SyntaxError,SyntaxError,TypeError,TypeError",
		`const k = await S.generateKey({name: 'AES-GCM', length: 128}, true, ['unwrapKey', 'decrypt', 'wrapKey', 'encrypt', 'encrypt']); return k.usages.join()`, "encrypt,decrypt,wrapKey,unwrapKey",
		`const k = await S.importKey('raw', new Uint8Array(32), 'AES-KW', true, ['wrapKey']); return JSON.stringify(await S.exportKey('jwk', k))`, `{"alg":"A256KW","ext":true,"k":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","key_ops":["wrapKey"],"kty":"oct"}`,
		`const k = await S.importKey('jwk', {kty: 'oct', k: 'AAAAAAAAAAAAAAAAAAAAAA', alg: 'A128CTR', ext: true, key_ops: ['encrypt', 'decrypt'], use: 'enc'}, 'AES-CTR', true, ['encrypt']); return k.usages + ':' + k.algorithm.length`, "encrypt:128",
		`const j = {kty: 'oct', k: 'AAAAAAAAAAAAAAAAAAAAAA'}; const imp = (jj, ex, u) => en(S.importKey('jwk', Object.assign({}, j, jj), 'AES-GCM', ex === undefined ? true : ex, u || ['encrypt'])); return [await imp({k: 'AAAAAAAAAAAAAAAAAAAAAA=='}), await imp({alg: 'A256GCM'}), await imp({key_ops: ['decrypt']}), await imp({key_ops: ['encrypt', 'encrypt']}), await imp({ext: false}), await imp({ext: false}, false), await imp({use: 'sig'}), await imp({kty: 'EC'}), await imp({kty: undefined}), await imp({k: undefined}), await imp({k: 'AAAA'}), await imp({k: '*'})].join()`,
		"DataError,DataError,DataError,DataError,DataError,ok,DataError,DataError,DataError,DataError,DataError,DataError",
		`return [await en(S.importKey('raw', new Uint8Array(17), 'AES-GCM', true, ['encrypt'])), await en(S.importKey('spki', new Uint8Array(16), 'AES-GCM', true, ['encrypt'])), await en(S.importKey('jwk', new Uint8Array(16), 'AES-GCM', true, ['encrypt'])), await en(S.importKey('raw', {kty: 'oct'}, 'AES-GCM', true, ['encrypt'])), await en(S.importKey('foo', new Uint8Array(16), 'AES-GCM', true, ['encrypt'])), await en(S.importKey('raw', new Uint8Array(16), 'AES-GCM', true, ['sign']))].join()`,
		"DataError,NotSupportedError,TypeError,TypeError,TypeError,SyntaxError",
		// usage and algorithm checks
		`const k = await S.generateKey({name: 'AES-GCM', length: 128}, false, ['encrypt']); return [await en(S.decrypt({name: 'AES-GCM', iv: new Uint8Array(12)}, k, new Uint8Array(16))), await en(S.encrypt({name: 'AES-CBC', iv: new Uint8Array(16)}, k, new Uint8Array(16))), await en(S.exportKey('raw', k)), await en(S.encrypt({name: 'AES-GCM', iv: new Uint8Array(12)}, {}, new Uint8Array(16)))].join()`,
		"InvalidAccessError,InvalidAccessError,InvalidAccessError,TypeError",
		`const k = await S.generateKey({name: 'AES-GCM', length: 128}, true, ['encrypt']); const iv = new Uint8Array(12); const p = S.encrypt({name: 'AES-GCM', iv}, k, new Uint8Array(4)); iv[0] = 1; const c1 = await p; return hex(c1) === hex(await S.encrypt({name: 'AES-GCM', iv: new Uint8Array(12)}, k, new Uint8Array(4)))`, "true",
	)
	noErrors(t, e)
}

func TestSubtleKDF(t *testing.T) {
	e := newCryptoEnv(t, "https://example.test/")
	asyncCheck(t, e,
		// RFC 6070
		`const k = await S.importKey('raw', utf8('password'), 'PBKDF2', false, ['deriveBits']); const r = []; for (const c of [1, 2, 4096]) r.push(hex(await S.deriveBits({name: 'PBKDF2', salt: utf8('salt'), iterations: c, hash: 'SHA-1'}, k, 160))); return r.join(':')`,
		"0c60c80f961f0e71f3a9b524af6012062fe037a6:ea6c014dc72d6f8ccd1ed92ace1d41f0d8de8957:4b007901b765489abead49d926f721d065a429c1",
		`const k = await S.importKey('raw', utf8('passwordPASSWORDpassword'), 'PBKDF2', false, ['deriveBits']); return hex(await S.deriveBits({name: 'PBKDF2', salt: utf8('saltSALTsaltSALTsaltSALTsaltSALTsalt'), iterations: 4096, hash: 'SHA-1'}, k, 200))`,
		"3d2eec4fe41c849b80c8d83662c0e44a8b291a964cf2f07038",
		// RFC 5869 test cases 1 and 3
		`const k = await S.importKey('raw', unhex('`+strings.Repeat("0b", 22)+`'), 'HKDF', false, ['deriveBits']); return hex(await S.deriveBits({name: 'HKDF', hash: 'SHA-256', salt: unhex('000102030405060708090a0b0c'), info: unhex('f0f1f2f3f4f5f6f7f8f9')}, k, 336))`,
		"3cb25f25faacd57a90434f64d0362f2a2d2d0a90cf1a5a4c5db02d56ecc4c5bf34007208d5b887185865",
		`const k = await S.importKey('raw', unhex('`+strings.Repeat("0b", 22)+`'), 'hkdf', false, ['deriveBits']); return hex(await S.deriveBits({name: 'HKDF', hash: 'SHA-256', salt: new Uint8Array(0), info: new Uint8Array(0)}, k, 336))`,
		"8da4e775a563c18f715f802a063c5a31b8a11f5c5ee1879ec3454e5f3c738d2d9d201395faa4b61a96c8",
		`const k = await S.importKey('raw', utf8('pw'), 'PBKDF2', false, ['deriveBits', 'deriveKey']); return JSON.stringify(k.algorithm) + ':' + k.usages + ':' + k.extractable + ':' + await en(S.exportKey('raw', k))`, `{"name":"PBKDF2"}:deriveKey,deriveBits:false:NotSupportedError`,
		`const k = await S.importKey('raw', utf8('pw'), 'PBKDF2', false, ['deriveBits']); const p = {name: 'PBKDF2', salt: new Uint8Array(4), iterations: 1, hash: 'SHA-256'}; return [await en(S.deriveBits(p, k)), await en(S.deriveBits(p, k, null)), await en(S.deriveBits(p, k, 0)), await en(S.deriveBits(p, k, 12)), await en(S.deriveBits(Object.assign({}, p, {iterations: 0}), k, 128)), await en(S.deriveBits(Object.assign({}, p, {iterations: 200000000}), k, 128)), await en(S.deriveBits({name: 'PBKDF2', salt: new Uint8Array(4), hash: 'SHA-256'}, k, 128)), await en(S.deriveBits(Object.assign({}, p, {hash: 'SHA-224'}), k, 128)), await en(S.deriveBits(Object.assign({}, p, {iterations: -1}), k, 128))].join()`,
		"OperationError,OperationError,ok,OperationError,OperationError,OperationError,TypeError,NotSupportedError,TypeError",
		`const k = await S.importKey('raw', utf8('pw'), 'HKDF', false, ['deriveKey']); const p = {name: 'HKDF', salt: new Uint8Array(4), info: new Uint8Array(0), hash: 'SHA-256'}; return [await en(S.deriveBits(p, k, 128)), await en(S.importKey('raw', utf8('pw'), 'HKDF', true, ['deriveKey'])), await en(S.importKey('jwk', {kty: 'oct', k: 'AA'}, 'HKDF', false, ['deriveKey'])), await en(S.importKey('raw', utf8('pw'), 'HKDF', false, ['sign'])), await en(S.importKey('raw', utf8('pw'), 'HKDF', false, []))].join()`,
		"InvalidAccessError,SyntaxError,NotSupportedError,SyntaxError,SyntaxError",
		`const k = await S.importKey('raw', utf8('pw'), 'HKDF', false, ['deriveBits']); const p = {name: 'HKDF', salt: new Uint8Array(4), info: new Uint8Array(0), hash: 'SHA-256'}; return [hex(await S.deriveBits(p, k, 0)), await en(S.deriveBits(p, k, 7)), await en(S.deriveBits(p, k)), await en(S.deriveBits(p, k, 255 * 256 + 8)), (await S.deriveBits(p, k, 255 * 256)).byteLength].join()`,
		",OperationError,OperationError,OperationError,8160",
		// deriveKey
		`const k = await S.importKey('raw', utf8('password'), 'PBKDF2', false, ['deriveKey']); const d = await S.deriveKey({name: 'PBKDF2', salt: utf8('salt'), iterations: 2, hash: 'SHA-1'}, k, {name: 'HMAC', hash: 'SHA-1', length: 160}, true, ['sign']); return hex(await S.exportKey('raw', d)) + ':' + JSON.stringify(d.algorithm)`,
		`ea6c014dc72d6f8ccd1ed92ace1d41f0d8de8957:{"name":"HMAC","hash":{"name":"SHA-1"},"length":160}`,
		`const k = await S.importKey('raw', utf8('password'), 'PBKDF2', false, ['deriveKey']); const p = {name: 'PBKDF2', salt: utf8('salt'), iterations: 1, hash: 'SHA-256'}; const d = await S.deriveKey(p, k, {name: 'AES-GCM', length: 256}, false, ['encrypt']); return d.algorithm.length + ':' + d.extractable + ':' + [await en(S.deriveKey(p, k, {name: 'AES-GCM', length: 100}, true, ['encrypt'])), await en(S.deriveKey(p, k, {name: 'HMAC', hash: 'SHA-1', length: 0}, true, ['sign'])), await en(S.deriveKey(p, k, 'HKDF', false, ['deriveBits'])), await en(S.deriveKey(p, k, 'SHA-256', false, ['sign'])), await en(S.deriveKey(p, k, {name: 'AES-GCM', length: 128}, true, [])), await en(S.deriveKey(p, k, {name: 'AES-GCM', length: 128}, true, ['sign']))].join()`,
		"256:false:OperationError,TypeError,OperationError,NotSupportedError,SyntaxError,SyntaxError",
		`const k = await S.importKey('raw', utf8('ikm'), 'HKDF', false, ['deriveKey']); const d = await S.deriveKey({name: 'HKDF', salt: new Uint8Array(1), info: new Uint8Array(1), hash: 'SHA-512'}, k, {name: 'HMAC', hash: 'SHA-512'}, true, ['verify']); return d.algorithm.length + ':' + (await S.exportKey('raw', d)).byteLength`, "1024:128",
	)
	noErrors(t, e)
}

func TestSubtleEC(t *testing.T) {
	e := newCryptoEnv(t, "https://example.test/")
	asyncCheck(t, e,
		`const p = await S.generateKey({name: 'ECDSA', namedCurve: 'P-256'}, false, ['sign', 'verify']); return [Object.keys(p).join(), JSON.stringify(p.privateKey.algorithm), p.privateKey.usages, p.publicKey.usages, p.publicKey.extractable, p.privateKey.extractable, p.publicKey.type, p.privateKey.type].join('|')`,
		`privateKey,publicKey|{"name":"ECDSA","namedCurve":"P-256"}|sign|verify|true|false|public|private`,
	)
	for _, c := range []struct{ curve, hash, size string }{{"P-256", "SHA-256", "64"}, {"P-384", "SHA-384", "96"}, {"P-521", "SHA-512", "132"}, {"P-521", "SHA-1", "132"}} {
		asyncCheck(t, e,
			`const p = await S.generateKey({name: 'ECDSA', namedCurve: '`+c.curve+`'}, true, ['sign', 'verify']); const alg = {name: 'ECDSA', hash: '`+c.hash+`'}; const s = await S.sign(alg, p.privateKey, utf8('m')); const ok = await S.verify(alg, p.publicKey, s, utf8('m')); const bad = await S.verify(alg, p.publicKey, s, utf8('n')); const short = await S.verify(alg, p.publicKey, s.slice(1), utf8('m'));
			const raw = await S.exportKey('raw', p.publicKey); const spki = await S.exportKey('spki', p.publicKey); const pkcs8 = await S.exportKey('pkcs8', p.privateKey); const jwk = await S.exportKey('jwk', p.privateKey); const jpub = await S.exportKey('jwk', p.publicKey);
			const pub2 = await S.importKey('spki', spki, {name: 'ECDSA', namedCurve: '`+c.curve+`'}, true, ['verify']); const pub3 = await S.importKey('raw', raw, {name: 'ECDSA', namedCurve: '`+c.curve+`'}, true, ['verify']); const pub4 = await S.importKey('jwk', jpub, {name: 'ECDSA', namedCurve: '`+c.curve+`'}, true, ['verify']);
			const priv2 = await S.importKey('pkcs8', pkcs8, {name: 'ECDSA', namedCurve: '`+c.curve+`'}, true, ['sign']); const priv3 = await S.importKey('jwk', jwk, {name: 'ECDSA', namedCurve: '`+c.curve+`'}, true, ['sign']);
			const s2 = await S.sign(alg, priv2, utf8('m')); const s3 = await S.sign(alg, priv3, utf8('m'));
			return [s.byteLength, ok, bad, short, await S.verify(alg, pub2, s2, utf8('m')), await S.verify(alg, pub3, s3, utf8('m')), await S.verify(alg, pub4, s, utf8('m')), hex(await S.exportKey('raw', pub4)) === hex(raw), hex(await S.exportKey('pkcs8', priv3)) === hex(pkcs8), Object.keys(jwk).join(' '), jwk.crv].join()`,
			c.size+",true,false,false,true,true,true,true,true,crv d ext key_ops kty x y,"+c.curve,
		)
	}
	asyncCheck(t, e,
		// compressed point import
		`const p = await S.generateKey({name: 'ECDSA', namedCurve: 'P-384'}, true, ['sign', 'verify']); const r = new Uint8Array(await S.exportKey('raw', p.publicKey)); const c = new Uint8Array(49); c[0] = 2 + (r[96] & 1); c.set(r.subarray(1, 49), 1); const k = await S.importKey('raw', c, {name: 'ECDSA', namedCurve: 'P-384'}, true, ['verify']); return hex(await S.exportKey('raw', k)) === hex(r)`, "true",
		`const p = await S.generateKey({name: 'ECDSA', namedCurve: 'P-256'}, true, ['sign', 'verify']); const spki = await S.exportKey('spki', p.publicKey); const pkcs8 = await S.exportKey('pkcs8', p.privateKey); const jwk = await S.exportKey('jwk', p.privateKey);
		return [await en(S.exportKey('raw', p.privateKey)), await en(S.exportKey('pkcs8', p.publicKey)), await en(S.exportKey('spki', p.privateKey)), await en(S.importKey('spki', spki, {name: 'ECDSA', namedCurve: 'P-384'}, true, ['verify'])), await en(S.importKey('pkcs8', pkcs8, {name: 'ECDSA', namedCurve: 'P-384'}, true, ['sign'])), await en(S.importKey('spki', spki, {name: 'ECDSA', namedCurve: 'P-256'}, true, ['sign'])), await en(S.importKey('raw', new Uint8Array(65), {name: 'ECDSA', namedCurve: 'P-256'}, true, ['verify'])), await en(S.importKey('jwk', Object.assign({}, jwk, {crv: 'P-384'}), {name: 'ECDSA', namedCurve: 'P-256'}, true, ['sign'])), await en(S.importKey('jwk', Object.assign({}, jwk, {alg: 'ES384'}), {name: 'ECDSA', namedCurve: 'P-256'}, true, ['sign'])), await en(S.importKey('jwk', Object.assign({}, jwk, {x: jwk.y}), {name: 'ECDSA', namedCurve: 'P-256'}, true, ['sign'])), await en(S.generateKey({name: 'ECDSA', namedCurve: 'P-192'}, true, ['sign'])), await en(S.generateKey({name: 'ECDSA'}, true, ['sign'])), await en(S.sign({name: 'ECDSA'}, p.privateKey, new Uint8Array(1))), await en(S.importKey('raw', new Uint8Array(65), 'ECDSA', true, ['verify'])), await en(S.generateKey({name: 'ECDSA', namedCurve: 'P-256'}, true, ['verify']))].join()`,
		"InvalidAccessError,InvalidAccessError,InvalidAccessError,DataError,DataError,SyntaxError,DataError,DataError,DataError,DataError,NotSupportedError,TypeError,TypeError,TypeError,SyntaxError",
		// ECDH
		`const a = await S.generateKey({name: 'ECDH', namedCurve: 'P-521'}, true, ['deriveBits']); const b = await S.generateKey({name: 'ECDH', namedCurve: 'P-521'}, true, ['deriveBits', 'deriveKey']); const x = await S.deriveBits({name: 'ECDH', public: b.publicKey}, a.privateKey); const y = await S.deriveBits({name: 'ECDH', public: a.publicKey}, b.privateKey, 528); const z = await S.deriveBits({name: 'ECDH', public: a.publicKey}, b.privateKey, 13);
		return [x.byteLength, hex(x) === hex(y), z.byteLength, new Uint8Array(z)[1] & 7, b.publicKey.usages.length, b.privateKey.usages.join(' ')].join()`,
		"66,true,2,0,0,deriveKey deriveBits",
		`const a = await S.generateKey({name: 'ECDH', namedCurve: 'P-256'}, true, ['deriveBits', 'deriveKey']); const b = await S.generateKey({name: 'ECDH', namedCurve: 'P-384'}, true, ['deriveBits']); const e = await S.generateKey({name: 'ECDSA', namedCurve: 'P-256'}, true, ['sign', 'verify']); const raw = await S.exportKey('raw', a.publicKey);
		const k1 = await S.deriveKey({name: 'ECDH', public: a.publicKey}, a.privateKey, {name: 'AES-GCM', length: 256}, true, ['encrypt']); const bits = await S.deriveBits({name: 'ECDH', public: a.publicKey}, a.privateKey, 256);
		return [hex(await S.exportKey('raw', k1)) === hex(bits), await en(S.deriveBits({name: 'ECDH', public: a.publicKey}, a.privateKey, 264)), await en(S.deriveBits({name: 'ECDH', public: b.publicKey}, a.privateKey, 128)), await en(S.deriveBits({name: 'ECDH', public: a.privateKey}, a.privateKey, 128)), await en(S.deriveBits({name: 'ECDH', public: e.publicKey}, a.privateKey, 128)), await en(S.deriveBits({name: 'ECDH', public: {}}, a.privateKey, 128)), await en(S.deriveBits({name: 'ECDH'}, a.privateKey, 128)), await en(S.importKey('raw', raw, {name: 'ECDH', namedCurve: 'P-256'}, true, ['deriveBits'])), (await S.importKey('raw', raw, {name: 'ECDH', namedCurve: 'P-256'}, true, [])).type, await en(S.deriveBits({name: 'ECDH', public: a.publicKey}, e.privateKey, 128))].join()`,
		"true,OperationError,InvalidAccessError,InvalidAccessError,InvalidAccessError,TypeError,TypeError,SyntaxError,public,InvalidAccessError",
		`const a = await S.generateKey({name: 'ECDH', namedCurve: 'P-384'}, true, ['deriveBits']); const j = await S.exportKey('jwk', a.privateKey); const k = await S.importKey('jwk', j, {name: 'ECDH', namedCurve: 'P-384'}, true, ['deriveBits']); const pk = await S.importKey('pkcs8', await S.exportKey('pkcs8', a.privateKey), {name: 'ECDH', namedCurve: 'P-384'}, true, ['deriveBits']); const pub = await S.importKey('spki', await S.exportKey('spki', a.publicKey), {name: 'ECDH', namedCurve: 'P-384'}, true, []);
		return [hex(await S.deriveBits({name: 'ECDH', public: pub}, k, 384)) === hex(await S.deriveBits({name: 'ECDH', public: a.publicKey}, pk, 384)), Object.keys(j).join(' '), await en(S.importKey('jwk', Object.assign({}, j, {use: 'sig'}), {name: 'ECDH', namedCurve: 'P-384'}, true, ['deriveBits']))].join()`,
		"true,crv d ext key_ops kty x y,DataError",
	)
	noErrors(t, e)
}

func TestSubtleOKP(t *testing.T) {
	e := newCryptoEnv(t, "https://example.test/")
	edPriv := "9d61b19deffd5a60ba844af492ec2cc44449c5697b326919703bac031cae7f60"
	edPub := "d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a"
	edSig := "e5564300c360ac729086e2cc806e828a84877f1eb8e5d974d873e065224901555fb8821590a33bacc61e39701cf9b46bd25bf5f0595bbe24655141438e7a100b"
	alicePriv := "77076d0a7318a57d3c16c17251b26645df4c2f87ebc0992ab177fba51db92c2a"
	alicePub := "8520f0098930a754748b7ddcb43ef75a0dbf3a0d26381af4eba4a98eaa9b4e6a"
	bobPub := "de9edb7d7b7dc1b4d35b61c2ece435373f8343c85b78674dadfc7e146f882b4f"
	asyncCheck(t, e,
		// RFC 8032 test 1
		`const k = await S.importKey('jwk', {kty: 'OKP', crv: 'Ed25519', d: b64u('`+edPriv+`'), x: b64u('`+edPub+`')}, 'Ed25519', true, ['sign']); const pub = await S.importKey('raw', unhex('`+edPub+`'), {name: 'ed25519'}, true, ['verify']); const s = await S.sign('Ed25519', k, new Uint8Array(0)); return hex(s) + ':' + await S.verify('Ed25519', pub, s, new Uint8Array(0)) + ':' + await S.verify('Ed25519', pub, s, new Uint8Array(1)) + ':' + JSON.stringify(k.algorithm)`,
		edSig+`:true:false:{"name":"Ed25519"}`,
		`const p = await S.generateKey('Ed25519', true, ['sign', 'verify']); const s = await S.sign('Ed25519', p.privateKey, utf8('m'));
		const pub2 = await S.importKey('spki', await S.exportKey('spki', p.publicKey), 'Ed25519', true, ['verify']); const priv2 = await S.importKey('pkcs8', await S.exportKey('pkcs8', p.privateKey), 'Ed25519', true, ['sign']); const j = await S.exportKey('jwk', p.privateKey); const priv3 = await S.importKey('jwk', j, 'Ed25519', true, ['sign']);
		return [await S.verify('Ed25519', pub2, s, utf8('m')), hex(await S.sign('Ed25519', priv2, utf8('m'))) === hex(s), hex(await S.sign('Ed25519', priv3, utf8('m'))) === hex(s), Object.keys(j).join(' '), j.crv, await S.verify('Ed25519', p.publicKey, s.slice(1), utf8('m')),
		await en(S.importKey('jwk', Object.assign({}, j, {x: b64u('`+edPub+`')}), 'Ed25519', true, ['sign'])), await en(S.importKey('jwk', Object.assign({}, j, {crv: 'X25519'}), 'Ed25519', true, ['sign'])), await en(S.importKey('jwk', Object.assign({}, j, {alg: 'ES256'}), 'Ed25519', true, ['sign'])), await en(S.importKey('raw', new Uint8Array(31), 'Ed25519', true, ['verify'])), await en(S.importKey('raw', new Uint8Array(32), 'Ed25519', true, ['sign'])), await en(S.exportKey('raw', p.privateKey)), await en(S.importKey('spki', await S.exportKey('spki', p.publicKey), 'X25519', true, []))].join()`,
		"true,true,true,alg crv d ext key_ops kty x,Ed25519,false,DataError,DataError,DataError,DataError,SyntaxError,InvalidAccessError,DataError",
		// RFC 7748 6.1
		`const a = await S.importKey('jwk', {kty: 'OKP', crv: 'X25519', d: b64u('`+alicePriv+`'), x: b64u('`+alicePub+`')}, 'X25519', true, ['deriveBits']); const b = await S.importKey('raw', unhex('`+bobPub+`'), 'x25519', true, []); return hex(await S.deriveBits({name: 'X25519', public: b}, a, 256)) + ':' + hex(await S.deriveBits({name: 'X25519', public: b}, a)) + ':' + hex(await S.deriveBits({name: 'X25519', public: b}, a, 12))`,
		"4a5d9d5ba4ce2de1728e3bf480350f25e07e21c947d19e3376f09b3c1e161742:4a5d9d5ba4ce2de1728e3bf480350f25e07e21c947d19e3376f09b3c1e161742:4a50",
		`const a = await S.generateKey('X25519', true, ['deriveBits', 'deriveKey']); const b = await S.generateKey({name: 'X25519'}, false, ['deriveBits']); const x = await S.deriveBits({name: 'X25519', public: b.publicKey}, a.privateKey, 256); const y = await S.deriveBits({name: 'X25519', public: a.publicKey}, b.privateKey, 256);
		const zero = await S.importKey('raw', new Uint8Array(32), 'X25519', true, []); const k8 = await S.importKey('pkcs8', await S.exportKey('pkcs8', a.privateKey), 'X25519', true, ['deriveBits']); const ks = await S.importKey('spki', await S.exportKey('spki', a.publicKey), 'X25519', true, []);
		return [hex(x) === hex(y), a.publicKey.usages.length, a.privateKey.usages.join(' '), await en(S.deriveBits({name: 'X25519', public: zero}, a.privateKey, 256)), await en(S.deriveBits({name: 'X25519', public: a.publicKey}, a.privateKey, 264)), hex(await S.deriveBits({name: 'X25519', public: ks}, k8)) === hex(await S.deriveBits({name: 'X25519', public: a.publicKey}, a.privateKey)), await en(S.importKey('raw', new Uint8Array(32), 'X25519', true, ['deriveBits'])), await en(S.generateKey('X25519', true, ['sign'])), Object.keys(await S.exportKey('jwk', a.privateKey)).join(' ')].join()`,
		"true,0,deriveKey deriveBits,OperationError,OperationError,true,SyntaxError,SyntaxError,crv d ext key_ops kty x",
	)
	noErrors(t, e)
}

func TestSubtleRSA(t *testing.T) {
	e := newCryptoEnv(t, "https://example.test/")
	gen := func(name, hash string, usages string) string {
		return `await S.generateKey({name: '` + name + `', modulusLength: 1024, publicExponent: new Uint8Array([1, 0, 1]), hash: '` + hash + `'}, true, ` + usages + `)`
	}
	asyncCheck(t, e,
		`const p = `+gen("RSASSA-PKCS1-v1_5", "SHA-256", "['sign', 'verify']")+`; const s = await S.sign('RSASSA-PKCS1-v1_5', p.privateKey, utf8('m')); const s2 = await S.sign('RSASSA-PKCS1-v1_5', p.privateKey, utf8('m'));
		const j = await S.exportKey('jwk', p.privateKey); const priv2 = await S.importKey('jwk', j, {name: 'RSASSA-PKCS1-v1_5', hash: 'SHA-256'}, true, ['sign']); const priv3 = await S.importKey('pkcs8', await S.exportKey('pkcs8', p.privateKey), {name: 'RSASSA-PKCS1-v1_5', hash: 'SHA-256'}, true, ['sign']); const pub2 = await S.importKey('spki', await S.exportKey('spki', p.publicKey), {name: 'RSASSA-PKCS1-v1_5', hash: 'SHA-256'}, true, ['verify']); const pub3 = await S.importKey('jwk', await S.exportKey('jwk', p.publicKey), {name: 'RSASSA-PKCS1-v1_5', hash: 'SHA-256'}, true, ['verify']);
		return [JSON.stringify(p.publicKey.algorithm), p.publicKey.algorithm.publicExponent instanceof Uint8Array, s.byteLength, hex(s) === hex(s2), await S.verify('RSASSA-PKCS1-v1_5', p.publicKey, s, utf8('m')), await S.verify('RSASSA-PKCS1-v1_5', pub2, s, utf8('x')), hex(await S.sign('RSASSA-PKCS1-v1_5', priv2, utf8('m'))) === hex(s), hex(await S.sign('RSASSA-PKCS1-v1_5', priv3, utf8('m'))) === hex(s), await S.verify('RSASSA-PKCS1-v1_5', pub3, s, utf8('m')), j.alg, Object.keys(j).join(' ')].join('|')`,
		`{"name":"RSASSA-PKCS1-v1_5","hash":{"name":"SHA-256"},"modulusLength":1024,"publicExponent":{"0":1,"1":0,"2":1}}|true|128|true|true|false|true|true|true|RS256|alg d dp dq e ext key_ops kty n p q qi`,
		`const p = `+gen("RSA-PSS", "SHA-1", "['sign', 'verify']")+`; const r = []; for (const sl of [0, 20, 32]) { const s = await S.sign({name: 'RSA-PSS', saltLength: sl}, p.privateKey, utf8('m')); r.push(await S.verify({name: 'RSA-PSS', saltLength: sl}, p.publicKey, s, utf8('m')) + '/' + await S.verify({name: 'RSA-PSS', saltLength: sl === 0 ? 20 : 0}, p.publicKey, s, utf8('m')) + '/' + await S.verify({name: 'RSA-PSS', saltLength: sl}, p.publicKey, s, utf8('n'))); }
		const s0 = await S.sign({name: 'RSA-PSS', saltLength: 0}, p.privateKey, utf8('m')); r.push(hex(s0) === hex(await S.sign({name: 'RSA-PSS', saltLength: 0}, p.privateKey, utf8('m')))); r.push(await en(S.sign({name: 'RSA-PSS'}, p.privateKey, utf8('m')))); r.push(await en(S.sign({name: 'RSA-PSS', saltLength: 200}, p.privateKey, utf8('m')))); r.push((await S.exportKey('jwk', p.publicKey)).alg); return r.join()`,
		"true/false/false,true/false/false,true/false/false,true,TypeError,OperationError,PS1",
		`const p = `+gen("RSA-OAEP", "SHA-256", "['encrypt', 'decrypt', 'wrapKey', 'unwrapKey']")+`; const c = await S.encrypt({name: 'RSA-OAEP', label: utf8('L')}, p.publicKey, utf8('secret')); const c2 = await S.encrypt('RSA-OAEP', p.publicKey, new Uint8Array(0));
		const aes = await S.generateKey({name: 'AES-GCM', length: 128}, true, ['encrypt']); const w = await S.wrapKey('raw', aes, p.publicKey, 'RSA-OAEP'); const u = await S.unwrapKey('raw', w, p.privateKey, {name: 'RSA-OAEP'}, 'AES-GCM', true, ['encrypt']);
		return [new TextDecoder().decode(await S.decrypt({name: 'RSA-OAEP', label: utf8('L')}, p.privateKey, c)), await en(S.decrypt({name: 'RSA-OAEP', label: utf8('M')}, p.privateKey, c)), (await S.decrypt('RSA-OAEP', p.privateKey, c2)).byteLength, await en(S.encrypt('RSA-OAEP', p.publicKey, new Uint8Array(100))), hex(await S.exportKey('raw', u)) === hex(await S.exportKey('raw', aes)), p.publicKey.usages.join(' '), p.privateKey.usages.join(' '), (await S.exportKey('jwk', p.publicKey)).alg].join()`,
		"secret,OperationError,0,OperationError,true,encrypt wrapKey,decrypt unwrapKey,RSA-OAEP-256",
		`const g = (o) => en(S.generateKey(Object.assign({name: 'RSA-PSS', modulusLength: 1024, publicExponent: new Uint8Array([1, 0, 1]), hash: 'SHA-256'}, o), true, ['sign', 'verify']));
		return [await g({modulusLength: 1025}), await g({modulusLength: 16392}), await g({modulusLength: 512}), await g({publicExponent: new Uint8Array([5])}), await g({publicExponent: [1, 0, 1]}), await g({publicExponent: new Uint16Array([1])}), await g({modulusLength: -1}), await g({hash: undefined}), await g({hash: 'SHA-3'}), await en(S.generateKey({name: 'RSA-PSS', modulusLength: 1024, publicExponent: new Uint8Array([1, 0, 1]), hash: 'SHA-256'}, true, ['encrypt']))].join()`,
		"OperationError,OperationError,OperationError,OperationError,TypeError,TypeError,TypeError,TypeError,NotSupportedError,SyntaxError",
		`const p = await S.generateKey({name: 'RSASSA-PKCS1-v1_5', modulusLength: 1032, publicExponent: new Uint8Array([3]), hash: 'SHA-1'}, true, ['sign', 'verify']); const s = await S.sign('RSASSA-PKCS1-v1_5', p.privateKey, utf8('m')); return p.publicKey.algorithm.modulusLength + ':' + Array.from(p.publicKey.algorithm.publicExponent) + ':' + await S.verify('RSASSA-PKCS1-v1_5', p.publicKey, s, utf8('m')) + ':' + (await S.exportKey('jwk', p.publicKey)).e`,
		"1024:3:true:Aw",
		`const p = `+gen("RSA-PSS", "SHA-256", "['sign', 'verify']")+`; const j = await S.exportKey('jwk', p.privateKey); const spki = await S.exportKey('spki', p.publicKey); const imp = (jj, u) => en(S.importKey('jwk', Object.assign({}, j, jj), {name: 'RSA-PSS', hash: 'SHA-256'}, true, u || ['sign']));
		return [await imp({alg: 'PS384'}), await imp({dp: j.dq}), await imp({p: undefined}), await imp({n: undefined}), await imp({kty: 'EC'}), await imp({}, ['verify']), await en(S.importKey('spki', spki, {name: 'RSA-PSS', hash: 'SHA-256'}, true, ['sign'])), await en(S.importKey('spki', new Uint8Array(10), {name: 'RSA-PSS', hash: 'SHA-256'}, true, ['verify'])), await en(S.importKey('raw', new Uint8Array(10), {name: 'RSA-PSS', hash: 'SHA-256'}, true, ['verify'])), await en(S.importKey('spki', spki, {name: 'RSA-PSS'}, true, ['verify'])), await en(S.exportKey('raw', p.publicKey)), await en(S.exportKey('spki', p.privateKey)), await en(S.importKey('spki', spki, {name: 'ECDSA', namedCurve: 'P-256'}, true, ['verify']))].join()`,
		"DataError,DataError,DataError,DataError,DataError,SyntaxError,SyntaxError,DataError,NotSupportedError,TypeError,NotSupportedError,InvalidAccessError,DataError",
	)
	noErrors(t, e)
}

func TestSubtleWrapJWK(t *testing.T) {
	e := newCryptoEnv(t, "https://example.test/")
	asyncCheck(t, e,
		// the wrapped bytes are the JWK as sorted-key JSON
		`const kek = await S.importKey('raw', new Uint8Array(16), 'AES-GCM', false, ['wrapKey', 'unwrapKey', 'decrypt']); const k = await S.importKey('raw', new Uint8Array(16).fill(7), {name: 'HMAC', hash: 'SHA-256'}, true, ['sign']); const p = {name: 'AES-GCM', iv: new Uint8Array(12)}; const w = await S.wrapKey('jwk', k, kek, p); const u = await S.unwrapKey('jwk', w, kek, p, {name: 'HMAC', hash: 'SHA-256'}, false, ['sign']);
		return new TextDecoder().decode(await S.decrypt(p, kek, w)) + '|' + u.usages + '|' + u.extractable + '|' + JSON.stringify(u.algorithm)`,
		`{"alg":"HS256","ext":true,"k":"BwcHBwcHBwcHBwcHBwcHBw","key_ops":["sign"],"kty":"oct"}|sign|false|{"name":"HMAC","hash":{"name":"SHA-256"},"length":128}`,
		`const kek = await S.importKey('raw', new Uint8Array(16), 'AES-GCM', false, ['wrapKey', 'unwrapKey', 'encrypt']); const p = {name: 'AES-GCM', iv: new Uint8Array(12)}; const enc = async s => S.encrypt(p, kek, utf8(s)); const u = async (s, alg, use) => en(S.unwrapKey('jwk', await enc(s), kek, p, alg || {name: 'HMAC', hash: 'SHA-256'}, true, use || ['sign']));
		return [await u('{nope'), await u('[]'), await u('{"k":"AAAA"}'), await u('{"kty":"oct","k":1}'), await u('{"kty":"oct","k":"AAAA","ext":"yes"}'), await u('{"kty":"oct","k":"AAAA"}'), await u('{"kty":"oct","k":"AAAA"} x'), await u('{"kty":"oct","k":"AAAA","key_ops":["verify"]}'), await u('{"kty":"oct","k":"AAAA"}', null, [])].join()`,
		"DataError,DataError,DataError,DataError,DataError,ok,DataError,DataError,SyntaxError",
		`const kek = await S.importKey('raw', new Uint8Array(16), 'AES-GCM', false, ['encrypt']); const k = await S.importKey('raw', new Uint8Array(16), 'AES-GCM', true, ['encrypt']); const nx = await S.importKey('raw', new Uint8Array(16), 'AES-GCM', false, ['encrypt']); const kek2 = await S.importKey('raw', new Uint8Array(16), 'AES-GCM', false, ['wrapKey']); const pk = await S.importKey('raw', utf8('pw'), 'PBKDF2', false, ['deriveBits']);
		return [await en(S.wrapKey('raw', k, kek, {name: 'AES-GCM', iv: new Uint8Array(12)})), await en(S.wrapKey('raw', nx, kek2, {name: 'AES-GCM', iv: new Uint8Array(12)})), await en(S.wrapKey('raw', k, kek2, {name: 'AES-CBC', iv: new Uint8Array(16)})), await en(S.wrapKey('raw', k, kek2, 'HMAC')), await en(S.wrapKey('spki', k, kek2, {name: 'AES-GCM', iv: new Uint8Array(12)})), await en(S.wrapKey('raw', pk, kek2, {name: 'AES-GCM', iv: new Uint8Array(12)}))].join()`,
		"InvalidAccessError,InvalidAccessError,InvalidAccessError,NotSupportedError,NotSupportedError,NotSupportedError",
	)
	noErrors(t, e)
}

func TestSubtleModernAPIs(t *testing.T) {
	e := newCryptoEnv(t, "https://example.test/")
	asyncCheck(t, e,
		`const p = await S.generateKey({name: 'ECDSA', namedCurve: 'P-256'}, false, ['sign', 'verify']); const pk = await S.getPublicKey(p.privateKey, ['verify']); const s = await S.sign({name: 'ECDSA', hash: 'SHA-256'}, p.privateKey, utf8('m'));
		return [pk.type, pk.extractable, pk.usages.join(), JSON.stringify(pk.algorithm), await S.verify({name: 'ECDSA', hash: 'SHA-256'}, pk, s, utf8('m')), hex(await S.exportKey('raw', pk)) === hex(await S.exportKey('raw', p.publicKey)), await en(S.getPublicKey(p.privateKey, ['sign'])), await en(S.getPublicKey(p.publicKey, ['verify'])), await en(S.getPublicKey(await S.generateKey({name: 'AES-GCM', length: 128}, true, ['encrypt']), []))].join()`,
		`public,true,verify,{"name":"ECDSA","namedCurve":"P-256"},true,true,SyntaxError,InvalidAccessError,NotSupportedError`,
		`const k = await S.importKey('raw-secret', new Uint8Array(16).fill(1), 'AES-GCM', true, ['encrypt']); const p = await S.generateKey('Ed25519', true, ['sign', 'verify']); const pub = await S.importKey('raw-public', await S.exportKey('raw-public', p.publicKey), 'Ed25519', true, ['verify']);
		return [hex(await S.exportKey('raw-secret', k)), await en(S.exportKey('raw-public', k)), await en(S.exportKey('raw-secret', p.publicKey)), pub.type, await en(S.importKey('raw-private', new Uint8Array(32), 'Ed25519', true, ['sign'])), await en(S.importKey('raw-public', new Uint8Array(16), 'AES-GCM', true, ['encrypt']))].join()`,
		"01010101010101010101010101010101,NotSupportedError,NotSupportedError,public,NotSupportedError,NotSupportedError",
	)
	noErrors(t, e)
}

func TestSubtleClone(t *testing.T) {
	e := newCryptoEnv(t, "https://example.test/")
	asyncCheck(t, e,
		`const k = await S.importKey('raw', new Uint8Array(16).fill(1), 'AES-GCM', false, ['encrypt']); const c = structuredClone(k); const p = {name: 'AES-GCM', iv: new Uint8Array(12)}; return [c !== k, c instanceof CryptoKey, c.algorithm !== k.algorithm, JSON.stringify(c.algorithm), c.usages.join(), c.extractable, hex(await S.encrypt(p, c, new Uint8Array(1))) === hex(await S.encrypt(p, k, new Uint8Array(1)))].join()`,
		`true,true,true,{"name":"AES-GCM","length":128},encrypt,false,true`,
		`const p = await S.generateKey({name: 'ECDSA', namedCurve: 'P-256'}, false, ['sign', 'verify']); const c = structuredClone(p); const s = await S.sign({name: 'ECDSA', hash: 'SHA-256'}, c.privateKey, utf8('m')); return await S.verify({name: 'ECDSA', hash: 'SHA-256'}, c.publicKey, s, utf8('m'))`, "true",
	)
	noErrors(t, e)
}

// TestSubtleOrdering: as in Chromium, cheap operations settle before the
// method returns; PBKDF2 settles later, in call order.
func TestSubtleOrdering(t *testing.T) {
	e := newCryptoEnv(t, "https://example.test/")
	asyncCheck(t, e,
		`const log = []; const k = await S.importKey('raw', new Uint8Array(16), {name: 'HMAC', hash: 'SHA-1'}, false, ['sign']);
		const ps = []; for (let i = 0; i < 20; i++) ps.push(S.digest('SHA-256', new Uint8Array(i * 5000)).then(() => log.push('d' + i)));
		ps.push(S.sign('HMAC', k, new Uint8Array(1)).then(() => log.push('s')));
		ps.push(S.decrypt('HMAC', k, new Uint8Array(1)).catch(() => log.push('rej')));
		ps.push(Promise.resolve().then(() => log.push('micro')));
		await Promise.all(ps); return log.join()`,
		"d0,d1,d2,d3,d4,d5,d6,d7,d8,d9,d10,d11,d12,d13,d14,d15,d16,d17,d18,d19,s,rej,micro",
		`const log = []; const k = await S.importKey('raw', utf8('pw'), 'PBKDF2', false, ['deriveBits']); const ps = [];
		for (let i = 0; i < 5; i++) ps.push(S.deriveBits({name: 'PBKDF2', salt: new Uint8Array(1), iterations: 1000 * (5 - i), hash: 'SHA-256'}, k, 256).then(() => log.push('p' + i)));
		ps.push(S.digest('SHA-1', new Uint8Array(1)).then(() => log.push('d')));
		ps.push(new Promise(r => setTimeout(r, 0)).then(() => log.push('t')));
		await Promise.all(ps); return log.slice(0, 1).concat(log.filter(x => x[0] === 'p')).join()`,
		"d,p0,p1,p2,p3,p4",
	)
}

// TestSubtleClosedWindow: work pending when the window closes is dropped
// without panics.
func TestSubtleClosedWindow(t *testing.T) {
	e := newCryptoEnv(t, "https://example.test/")
	e.Eval(`window.done = 0; (async () => { const k = await S.importKey('raw', utf8('pw'), 'PBKDF2', false, ['deriveBits']); window.started = true; S.deriveBits({name: 'PBKDF2', salt: utf8('s'), iterations: 50000000, hash: 'SHA-512'}, k, 512).then(() => done = 1, () => done = 2); for (let i = 0; i < 10; i++) S.digest('SHA-1', new Uint8Array(1)).then(() => done++); })()`)
	if !e.WaitJS(10*time.Second, "window.started === true") {
		t.Fatal("import did not finish")
	}
	start := time.Now()
	e.W.Close()
	e.RunTasks()
	time.Sleep(50 * time.Millisecond)
	e.RunTasks()
	if time.Since(start) > 5*time.Second {
		t.Errorf("closing took %v", time.Since(start))
	}
}
