package webapi_test

import "testing"

// TestSubtleErrorTypes covers the exception types of usage and parameter
// errors and the order of argument copying (WPT WebCryptoAPI).
func TestSubtleErrorTypes(t *testing.T) {
	e := newCryptoEnv(t, "https://example.test/")
	asyncCheck(t, e,
		// a KeyUsage the algorithm does not allow: SyntaxError; not a KeyUsage at all: TypeError
		`return [await en(S.generateKey({name: 'AES-CBC', length: 128}, true, ['encrypt', 'encapsulateKey'])), await en(S.generateKey({name: 'AES-CBC', length: 128}, true, ['bogus'])), await en(S.importKey('raw', new Uint8Array(16), 'HMAC', true, ['decapsulateBits'])), await en(S.generateKey('Ed25519', true, ['deriveBits']))].join()`,
		"SyntaxError,TypeError,TypeError,SyntaxError",
		// deriveBits length is [EnforceRange] unsigned long?
		`const k = await S.importKey('raw', new Uint8Array(16), 'HKDF', false, ['deriveBits']); const p = {name: 'HKDF', hash: 'SHA-256', salt: new Uint8Array(), info: new Uint8Array()};
		return [await en(S.deriveBits(p, k, -8)), await en(S.deriveBits(p, k, NaN)), await en(S.deriveBits(p, k, 2 ** 32 + 8)), await en(S.deriveBits(p, k, 7)), (await S.deriveBits(p, k, 128)).byteLength].join()`,
		"TypeError,TypeError,TypeError,OperationError,16",
		// data is copied after the algorithm is normalized
		`const k = await S.importKey('raw', new Uint8Array(16), 'AES-CTR', false, ['encrypt']); const d = new Uint8Array([1, 2, 3]); const want = hex(await S.encrypt({name: 'AES-CTR', counter: new Uint8Array(16), length: 64}, k, new Uint8Array([9, 2, 3])));
		const got = hex(await S.encrypt({counter: new Uint8Array(16), length: 64, get name() { d[0] = 9; return 'AES-CTR' }}, k, d));
		const d2 = new Uint8Array(8); const r = await S.digest({get name() { d2.buffer.transfer(); return 'SHA-256' }}, d2);
		return [got === want, hex(r) === hex(await S.digest('SHA-256', new Uint8Array(0)))].join()`,
		"true,true",
	)
	noErrors(t, e)
}

func TestSubtleSHA3(t *testing.T) {
	e := newCryptoEnv(t, "https://example.test/")
	asyncCheck(t, e,
		`return hex(await S.digest('SHA3-256', utf8('abc')))`, "3a985da74fe225b2045c172d6bd390bd855f086e3e9d525b46bfe24511431532",
		`return hex(await S.digest('sha3-512', new Uint8Array(0))).slice(0, 16)`, "a69f73cca23a9ac5",
		// cSHAKE128 with empty N and S is SHAKE128
		`return hex(await S.digest({name: 'cSHAKE128', outputLength: 256}, new Uint8Array(0)))`, "7f9c2ba4e88f827d616045507605853ed73b8093f6efbc88eb1a6eacfa66ef26",
		`return [(await S.digest({name: 'cSHAKE256', outputLength: 0}, new Uint8Array(1))).byteLength, await en(S.digest({name: 'cSHAKE256', outputLength: 12}, new Uint8Array(1))), await en(S.digest({name: 'cSHAKE256'}, new Uint8Array(1))), await en(S.digest({name: 'cSHAKE256', outputLength: 2 ** 32 - 8}, new Uint8Array(1)))].join()`,
		"0,NotSupportedError,TypeError,OperationError",
		// SHA-3 is not a hash for the main specification's algorithms
		`return en(S.generateKey({name: 'HMAC', hash: 'SHA3-256'}, true, ['sign']))`, "NotSupportedError",
		// NIST SP 800-185 KMAC sample #1
		`const k = await S.importKey('raw-secret', unhex('404142434445464748494a4b4c4d4e4f505152535455565758595a5b5c5d5e5f'), 'KMAC128', true, ['sign', 'verify']); const p = {name: 'KMAC128', outputLength: 256}; const m = unhex('00010203'); const s = await S.sign(p, k, m);
		return [hex(s), await S.verify(p, k, s, m), await S.verify({name: 'KMAC128', outputLength: 256, customization: utf8('x')}, k, s, m), JSON.stringify(k.algorithm), (await S.exportKey('jwk', k)).alg, await en(S.importKey('raw', new Uint8Array(16), 'KMAC128', true, ['sign']))].join()`,
		`e5780b0d3ea6f7d3a429c5706aa43a00fadbd7d49628839e3187243f456ee14e,true,false,{"name":"KMAC128","length":256},K128,NotSupportedError`,
		`const k = await S.generateKey('KMAC256', true, ['sign']); return [k.algorithm.length, await en(S.generateKey({name: 'KMAC128', length: 12}, true, ['sign'])), await en(S.generateKey('KMAC128', true, ['encrypt']))].join()`,
		"256,NotSupportedError,SyntaxError",
	)
	noErrors(t, e)
}

func TestSubtleMLKEM(t *testing.T) {
	e := newCryptoEnv(t, "https://example.test/")
	asyncCheck(t, e,
		`const p = await S.generateKey('ML-KEM-768', true, ['encapsulateBits', 'decapsulateBits', 'encapsulateKey', 'decapsulateKey']); const eb = await S.encapsulateBits('ML-KEM-768', p.publicKey); const ss = await S.decapsulateBits('ML-KEM-768', p.privateKey, eb.ciphertext);
		return [Object.keys(eb).join(), eb.ciphertext.byteLength, eb.sharedKey.byteLength, hex(ss) === hex(eb.sharedKey), p.publicKey.usages.join(), p.privateKey.usages.join(), JSON.stringify(p.publicKey.algorithm)].join()`,
		`ciphertext,sharedKey,1088,32,true,encapsulateKey,encapsulateBits,decapsulateKey,decapsulateBits,{"name":"ML-KEM-768"}`,
		`const p = await S.generateKey('ML-KEM-1024', true, ['encapsulateKey', 'decapsulateKey']); const ek = await S.encapsulateKey('ML-KEM-1024', p.publicKey, 'AES-GCM', true, ['encrypt']); const dk = await S.decapsulateKey('ML-KEM-1024', p.privateKey, ek.ciphertext, 'AES-GCM', true, ['encrypt']);
		return [ek.sharedKey.algorithm.length, hex(await S.exportKey('raw', ek.sharedKey)) === hex(await S.exportKey('raw', dk)), await en(S.decapsulateBits('ML-KEM-1024', p.privateKey, ek.ciphertext)), await en(S.encapsulateBits('ML-KEM-768', p.publicKey)), await en(S.decapsulateKey('ML-KEM-1024', p.privateKey, new Uint8Array(5), 'AES-GCM', true, ['encrypt']))].join()`,
		"256,true,InvalidAccessError,InvalidAccessError,OperationError",
		// formats round-trip; seed-only PKCS#8
		`const p = await S.generateKey('ML-KEM-768', true, ['decapsulateBits']); const pk8 = new Uint8Array(await S.exportKey('pkcs8', p.privateKey)); const seed = new Uint8Array(await S.exportKey('raw-seed', p.privateKey)); const jwk = await S.exportKey('jwk', p.privateKey); const spki = await S.exportKey('spki', p.publicKey);
		const k2 = await S.importKey('pkcs8', pk8, 'ML-KEM-768', true, ['decapsulateBits']); const k3 = await S.importKey('jwk', jwk, 'ML-KEM-768', true, ['decapsulateBits']); const pub = await S.importKey('spki', spki, 'ML-KEM-768', true, []);
		return [pk8.length, hex(pk8.slice(0, 22)), seed.length, jwk.kty, jwk.alg, hex(await S.exportKey('raw-seed', k2)) === hex(seed), k3.type, pub.type, await en(S.importKey('raw-seed', new Uint8Array(32), 'ML-KEM-768', true, ['decapsulateBits'])), await en(S.importKey('raw', new Uint8Array(32), 'ML-KEM-768', true, [])), await en(S.importKey('jwk', Object.assign({}, jwk, {alg: 'ML-KEM-1024'}), 'ML-KEM-768', true, ['decapsulateBits'])), await en(S.exportKey('raw-seed', p.publicKey))].join()`,
		"86,3054020100300b060960864801650304040204428040,64,AKP,ML-KEM-768,true,private,public,DataError,NotSupportedError,DataError,InvalidAccessError",
		// getPublicKey and ML-KEM-512 (not in the standard library)
		`const p = await S.generateKey('MLKEM768-X25519', false, ['decapsulateBits']); const pk = await S.getPublicKey(p.privateKey, ['encapsulateBits']); const eb = await S.encapsulateBits('MLKEM768-X25519', pk);
		return [eb.ciphertext.byteLength, hex(await S.decapsulateBits('MLKEM768-X25519', p.privateKey, eb.ciphertext)) === hex(eb.sharedKey), await en(S.generateKey('ML-KEM-512', true, ['decapsulateBits']))].join()`,
		"1120,true,NotSupportedError",
	)
	noErrors(t, e)
}

func TestSubtleMLDSA(t *testing.T) {
	e := newCryptoEnv(t, "https://example.test/")
	asyncCheck(t, e,
		`const p = await S.generateKey('ML-DSA-44', true, ['sign', 'verify']); const m = utf8('msg'); const s = await S.sign('ML-DSA-44', p.privateKey, m); const c = {name: 'ML-DSA-44', context: utf8('ctx')}; const sc = await S.sign(c, p.privateKey, m);
		return [s.byteLength, await S.verify('ML-DSA-44', p.publicKey, s, m), await S.verify('ML-DSA-44', p.publicKey, s, utf8('x')), await S.verify(c, p.publicKey, sc, m), await S.verify('ML-DSA-44', p.publicKey, sc, m), await en(S.sign({name: 'ML-DSA-44', context: new Uint8Array(256)}, p.privateKey, m)), await en(S.sign('ML-DSA-44', p.publicKey, m)), (await S.exportKey('raw-public', p.publicKey)).byteLength, (await S.exportKey('raw-seed', p.privateKey)).byteLength].join()`,
		"2420,true,false,true,false,OperationError,InvalidAccessError,1312,32",
		`const p = await S.generateKey('ML-DSA-65', true, ['sign']); const jwk = await S.exportKey('jwk', p.privateKey); const k = await S.importKey('jwk', jwk, 'ML-DSA-65', false, ['sign']); const pk8 = await S.exportKey('pkcs8', p.privateKey); const k2 = await S.importKey('pkcs8', pk8, 'ML-DSA-65', true, ['sign']);
		return [jwk.kty, jwk.alg, typeof jwk.priv, k.type, (await S.exportKey('raw-seed', k2)).byteLength, await en(S.importKey('pkcs8', pk8, 'ML-DSA-87', true, ['sign'])), await en(S.generateKey('ML-DSA-44', true, ['encrypt'])), await en(S.generateKey('SLH-DSA-SHA2-128s', true, ['sign']))].join()`,
		"AKP,ML-DSA-65,string,private,32,DataError,SyntaxError,NotSupportedError",
	)
	noErrors(t, e)
}

func TestSubtleSupports(t *testing.T) {
	e := newCryptoEnv(t, "https://example.test/")
	check(t, e,
		`var sup = (...a) => SubtleCrypto.supports(...a); [sup('generateKey', {name: 'AES-GCM', length: 256}), sup('generateKey', {name: 'AES-GCM', length: 192}), sup('generateKey', {name: 'AES-GCM', length: 100}), sup('GENERATEKEY', 'AES-GCM'), sup('sign', 'AES-GCM'), sup('digest', 'SHA3-256'), sup('digest', 'ChaCha20-Poly1305')].join()`,
		"true,true,false,false,false,true,false",
		`[sup('encrypt', {name: 'AES-CBC', iv: new Uint8Array(10)}), sup('encrypt', {name: 'AES-CTR', counter: new Uint8Array(16), length: 129}), sup('generateKey', {name: 'AES-GCM', length: 256, bogus: 1}), sup('deriveBits', {name: 'HKDF', hash: 'SHA-256', salt: new Uint8Array(), info: new Uint8Array()}), sup('deriveBits', {name: 'HKDF', hash: 'SHA-256', salt: new Uint8Array(), info: new Uint8Array()}, 256)].join()`,
		"false,false,false,false,true",
		`[sup('encapsulateKey', 'ML-KEM-768', {name: 'HMAC', hash: 'SHA-256', length: 256}), sup('encapsulateKey', 'ML-KEM-768', 'Ed25519'), sup('decapsulateKey', 'ML-KEM-768', {name: 'HMAC', hash: 'SHA-256', length: 128}), sup('getPublicKey', 'ML-DSA-44'), sup('getPublicKey', 'AES-GCM'), sup('sign', {name: 'ML-DSA-87', context: new Uint8Array(256)})].join()`,
		"true,false,false,true,false,false",
		`[sup('deriveKey', {name: 'HKDF', hash: 'SHA-256', salt: new Uint8Array(), info: new Uint8Array()}, {name: 'HMAC', hash: 'SHA-256'}), sup('deriveKey', {name: 'HKDF', hash: 'SHA-256', salt: new Uint8Array(), info: new Uint8Array()}, {name: 'HMAC', hash: 'SHA-256', length: 65288}), sup('wrapKey', {name: 'AES-GCM', iv: new Uint8Array(12)}), sup('unwrapKey', 'AES-KW', 'HKDF')].join()`,
		"true,false,true,true",
		`try { SubtleCrypto.supports('digest'); 'no' } catch (e) { e.name }`, "TypeError",
	)
	noErrors(t, e)
}

func TestSubtleCurveEdges(t *testing.T) {
	e := newCryptoEnv(t, "https://example.test/")
	asyncCheck(t, e,
		// SPKI with a compressed P-256 point (crypto/x509 refuses those)
		`const p = await S.generateKey({name: 'ECDSA', namedCurve: 'P-256'}, true, ['sign']); const raw = new Uint8Array(await S.exportKey('raw', p.publicKey)); const spki = new Uint8Array(await S.exportKey('spki', p.publicKey));
		const c = new Uint8Array(33); c[0] = 2 + (raw[64] & 1); c.set(raw.slice(1, 33), 1); const cspki = new Uint8Array(59); cspki.set([0x30, 57], 0); cspki.set(spki.slice(2, 23), 2); cspki.set([0x03, 34, 0], 23); cspki.set(c, 26);
		const k = await S.importKey('spki', cspki, {name: 'ECDSA', namedCurve: 'P-256'}, true, ['verify']); return [hex(await S.exportKey('raw', k)) === hex(raw), await en(S.importKey('spki', cspki, {name: 'ECDSA', namedCurve: 'P-384'}, true, ['verify']))].join()`,
		"true,DataError",
		// Ed25519: a small-order public key never verifies
		`const k = await S.importKey('raw', unhex('c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac03fa'), 'Ed25519', false, ['verify']); const sig = new Uint8Array(64); sig.set(unhex('c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac037a'));
		return await S.verify('Ed25519', k, sig, new Uint8Array(0))`, "false",
	)
	noErrors(t, e)
}
