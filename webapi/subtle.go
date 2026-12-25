package webapi

// Web Crypto API: crypto.subtle (SubtleCrypto) and CryptoKey, on the Go
// standard library. Only installed in secure contexts (the predicate of
// window.isSecureContext), as in Chromium: elsewhere crypto.subtle is
// undefined and neither interface is on the global.
//
// Every SubtleCrypto method returns a promise; argument conversion and
// algorithm normalization errors reject it (never throw). Chromium (156)
// completes most operations synchronously, settling the promise before the
// method returns; only RSA key generation and PBKDF2 complete later. The
// same split is used here, plus a size bound, so promise ordering matches:
//
//   - cheap operations run on the event loop and settle at once;
//   - PBKDF2 and operations on more than subtleSyncMaxBytes of data run on
//     one FIFO worker goroutine per window (settling in call order);
//   - heavy ones (RSA key generation, RSA work on keys of 4096 bits and
//     more, PBKDF2 with many iterations) go to a second queue served by at
//     most subtleHeavyPerWindow goroutines per window, also bounded
//     process-wide by subtleHeavySem.
//
// Off-loop results are settled from a task posted with Window.Post and
// dropped once the window is closed (its context is canceled; PBKDF2 also
// stops computing).
//
// Files: subtle_alg.go (registry, normalization), subtle_key.go (CryptoKey
// data), subtle_ops.go (dispatch), subtle_aes.go, subtle_hmac.go (digest,
// HMAC, HKDF, PBKDF2), subtle_rsa.go, subtle_ec.go (ECDSA, ECDH, Ed25519,
// X25519), subtle_jwk.go; from the Modern Algorithms draft, subtle_sha3.go
// (SHA-3, cSHAKE, KMAC), subtle_pq.go (ML-KEM, ML-DSA, hybrid KEMs) and
// subtle_supports.go (SubtleCrypto.supports).
//
// Argument handling follows the specification's step order: WebIDL
// conversion of every argument (TypeError), then algorithm normalization
// (NotSupportedError, TypeError), then copying of BufferSource data, so
// a getter on the algorithm that alters or detaches a buffer is
// observed.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"sync"

	"browser/dom"
	"browser/js"
)

const (
	subtleHeavyPerWindow = 2
	subtleSyncMaxBytes   = 16 << 20
)

// Execution modes of an operation.
type cryptoMode int

const (
	modeSync cryptoMode = iota
	modeFIFO
	modeHeavy
)

// dataMode picks the mode of an operation on n bytes of input.
func dataMode(n int) cryptoMode {
	if n > subtleSyncMaxBytes {
		return modeFIFO
	}
	return modeSync
}

// subtleHeavySem bounds heavy Web Crypto jobs across all windows.
var subtleHeavySem = make(chan struct{}, max(2, runtime.NumCPU()/2))

type subtleState struct {
	w        *Window
	keyClass *Class
	method   string // current SubtleCrypto method (error messages)
	cheap    jobQueue
	heavy    jobQueue
}

// jobQueue runs jobs in FIFO order on at most max goroutines, started on
// demand (no goroutine lingers while the queue is empty).
type jobQueue struct {
	mu      sync.Mutex
	jobs    []func()
	running int
	max     int
}

func (q *jobQueue) push(fn func()) {
	q.mu.Lock()
	q.jobs = append(q.jobs, fn)
	start := q.running < q.max
	if start {
		q.running++
	}
	q.mu.Unlock()
	if start {
		go q.work()
	}
}

func (q *jobQueue) work() {
	for {
		q.mu.Lock()
		if len(q.jobs) == 0 {
			q.running--
			q.mu.Unlock()
			return
		}
		fn := q.jobs[0]
		q.jobs[0] = nil
		q.jobs = q.jobs[1:]
		q.mu.Unlock()
		fn()
	}
}

// clonedKey is the structured-clone form of a CryptoKey.
type clonedKey struct{ k *cryptoKey }

func (w *Window) installSubtleCrypto() {
	s := &subtleState{w: w}
	s.cheap.max = 1
	s.heavy.max = subtleHeavyPerWindow
	// Registered in every window so the cloneable indices agree between
	// windows (the index travels with the serialized value).
	w.RegisterCloneable(func(o *js.Object) (any, bool) {
		if h, ok := o.Host().(*keyHandle); ok {
			return clonedKey{h.k}, true
		}
		return nil, false
	}, func(v any) js.Value {
		ck, ok := v.(clonedKey)
		if !ok || s.keyClass == nil {
			return js.Undefined
		}
		return s.wrapKeyObj(ck.k)
	})
	if !w.secureContext() {
		// crypto.randomUUID is [SecureContext] too (Chromium hides it)
		if cr := w.classes["Crypto"]; cr != nil {
			cr.Proto().Delete(w.rt, "randomUUID")
		}
		return
	}
	s.installCryptoKey()
	sc := w.DefineClass("SubtleCrypto", "", nil, 0)
	s.method1(sc, "encrypt", 3, func(c *Call) js.Value { return s.encryptDecrypt(c, true) })
	s.method1(sc, "decrypt", 3, func(c *Call) js.Value { return s.encryptDecrypt(c, false) })
	s.method1(sc, "sign", 3, s.sign)
	s.method1(sc, "verify", 4, s.verify)
	s.method1(sc, "digest", 2, s.digest)
	s.method1(sc, "generateKey", 3, s.generateKey)
	s.method1(sc, "deriveKey", 5, s.deriveKey)
	s.method1(sc, "deriveBits", 2, s.deriveBits)
	s.method1(sc, "importKey", 5, s.importKey)
	s.method1(sc, "exportKey", 2, s.exportKey)
	s.method1(sc, "wrapKey", 4, s.wrapKey)
	s.method1(sc, "unwrapKey", 7, s.unwrapKey)
	s.method1(sc, "getPublicKey", 2, s.getPublicKey)
	s.method1(sc, "encapsulateKey", 5, s.encapsulateKey)
	s.method1(sc, "encapsulateBits", 2, s.encapsulateBits)
	s.method1(sc, "decapsulateKey", 6, s.decapsulateKey)
	s.method1(sc, "decapsulateBits", 3, s.decapsulateBits)
	sc.defineOp(sc.Ctor(), "supports", 2, w.wrapFn("SubtleCrypto.supports", s.supports))
	// WebIDL operations are enumerable (js.Class.Method defines them
	// non-enumerable).
	for _, name := range []string{"encrypt", "decrypt", "sign", "verify", "digest", "generateKey", "deriveKey",
		"deriveBits", "importKey", "exportKey", "wrapKey", "unwrapKey", "getPublicKey", "encapsulateKey",
		"encapsulateBits", "decapsulateKey", "decapsulateBits"} {
		enumerable(sc.Proto(), name)
	}
	enumerable(sc.JS.Ctor(), "supports")
	obj := w.rt.NewHostObject(sc.JS, s)
	if cr := w.Class("Crypto"); cr != nil {
		cr.Getter("subtle", func(c *Call) js.Value { return obj.Value() })
	}
}

// enumerable makes the method o[name] enumerable.
func enumerable(o *js.Object, name string) {
	if v, ok := o.OwnDataValue(js.StrKey(name)); ok {
		o.DefineDataProperty(name, v, true, true, true)
	}
}

func (s *subtleState) installCryptoKey() {
	w := s.w
	kc := w.DefineClass("CryptoKey", "", nil, 0)
	s.keyClass = kc
	handle := func(c *Call) *keyHandle { return HostAs[*keyHandle](c) }
	kc.Getter("type", func(c *Call) js.Value { return Str(handle(c).k.typ) })
	kc.Getter("extractable", func(c *Call) js.Value { return Bool(handle(c).k.extractable) })
	kc.Getter("algorithm", func(c *Call) js.Value {
		h := handle(c)
		if h.alg.IsUndefined() {
			h.alg = s.algorithmObject(h.k)
		}
		return h.alg
	})
	kc.Getter("usages", func(c *Call) js.Value {
		h := handle(c)
		if h.usages.IsUndefined() {
			h.usages = w.StrArray(h.k.usages.list())
		}
		return h.usages
	})
}

// method1 defines a promise-returning SubtleCrypto method: every exception
// (brand check, argument conversion, normalization) rejects the promise.
func (s *subtleState) method1(cl *Class, name string, length int, body Fn) {
	w := s.w
	full := "SubtleCrypto." + name
	cl.defineOp(cl.Proto(), name, length, w.wrapFn(full, func(c *Call) (ret js.Value) {
		c.Name = full
		defer func() {
			if r := recover(); r != nil {
				ts, ok := r.(throwSignal)
				var ie *js.InterruptedError
				if !ok || errors.As(ts.err, &ie) {
					panic(r)
				}
				ret = w.RejectedPromise(ts.err)
			}
		}()
		if _, ok := c.Host().(*subtleState); !ok {
			c.Throw(TypeErr("Failed to execute '%s' on 'SubtleCrypto': Illegal invocation", name))
		}
		s.method = name
		return body(c)
	}))
}

// ---------------------------------------------------------------------------
// Asynchronous completion

// jwkJSON is an exported JWK as JSON text (sorted keys, as Chromium
// serializes it).
type jwkJSON []byte

// run performs job (now or on a worker, by mode) and returns a promise
// settled with its result.
func (s *subtleState) run(mode cryptoMode, job func(ctx context.Context) (any, error)) js.Value {
	return s.runN(mode, 0, job)
}

// subtleJobCharge holds the page budget charge of a queued job.
type subtleJobCharge struct{ c *netCharge }

// runN is run for a job that holds about held bytes of Go memory (its
// copy of the input data, its output) while it is queued or running off
// the event loop: they are charged to the page budget meanwhile. A job
// that does not fit runs at once on the event loop instead
// (backpressure: its bytes are then held only during the call), so that
// queued jobs on big inputs cannot grow without bound and none fails.
func (s *subtleState) runN(mode cryptoMode, held int64, job func(ctx context.Context) (any, error)) js.Value {
	w := s.w
	var jc *subtleJobCharge
	if mode != modeSync && held > 0 {
		nb := w.netBudget()
		if nb.chargeSync(held) {
			jc = &subtleJobCharge{c: &netCharge{b: nb, n: held}}
			// a job dropped with a closed window returns the bytes too
			runtime.AddCleanup(jc, (*netCharge).release, jc.c)
		} else {
			mode = modeSync
		}
	}
	p, resolve, reject := w.NewPromise()
	ctx := w.ctx
	done := func() {
		if jc != nil {
			jc.c.release()
		}
	}
	if mode == modeSync {
		res, err := safeCrypto(ctx, job)
		if err == nil {
			var v js.Value
			if v, err = s.resultToJS(res); err == nil {
				resolve(v)
				return p.Value()
			}
		}
		reject(w.ErrorValue(err))
		return p.Value()
	}
	heavy := mode == modeHeavy
	q := &s.cheap
	if heavy {
		q = &s.heavy
	}
	q.push(func() {
		if ctx.Err() != nil {
			done()
			return
		}
		if heavy {
			select {
			case subtleHeavySem <- struct{}{}:
			case <-ctx.Done():
				done()
				return
			}
			defer func() { <-subtleHeavySem }()
		}
		res, err := safeCrypto(ctx, job)
		if ctx.Err() != nil {
			done()
			return
		}
		w.Post("crypto", func() {
			done()
			if err != nil {
				reject(w.ErrorValue(err))
				return
			}
			v, err := s.resultToJS(res)
			if err != nil {
				reject(w.ErrorValue(err))
				return
			}
			resolve(v)
		})
	})
	return p.Value()
}

// safeCrypto runs job, turning a panic (a stdlib parser on hostile input,
// a bug) into an OperationError.
func safeCrypto(ctx context.Context, job func(ctx context.Context) (any, error)) (res any, err error) {
	defer func() {
		if r := recover(); r != nil {
			res, err = nil, DOMErr("OperationError", fmt.Sprintf("internal error: %v", r))
		}
	}()
	return job(ctx)
}

func (s *subtleState) resultToJS(res any) (js.Value, error) {
	w := s.w
	switch x := res.(type) {
	case []byte:
		if x == nil {
			x = []byte{}
		}
		return w.rt.NewArrayBuffer(x).Value(), nil
	case bool:
		return Bool(x), nil
	case *cryptoKey:
		return s.wrapKeyObj(x), nil
	case keyPair:
		o := w.rt.NewObject()
		o.DefineDataProperty("privateKey", s.wrapKeyObj(x.priv), true, true, true)
		o.DefineDataProperty("publicKey", s.wrapKeyObj(x.pub), true, true, true)
		return o.Value(), nil
	case jwkJSON:
		return w.rt.JSONParse(string(x))
	case encapsulated:
		o := w.rt.NewObject()
		o.DefineDataProperty("ciphertext", w.rt.NewArrayBuffer(x.ciphertext).Value(), true, true, true)
		o.DefineDataProperty("sharedKey", w.rt.NewArrayBuffer(x.sharedKey).Value(), true, true, true)
		return o.Value(), nil
	case encapsulatedKey:
		o := w.rt.NewObject()
		o.DefineDataProperty("ciphertext", w.rt.NewArrayBuffer(x.ciphertext).Value(), true, true, true)
		o.DefineDataProperty("sharedKey", s.wrapKeyObj(x.sharedKey), true, true, true)
		return o.Value(), nil
	}
	return js.Undefined, DOMErr("OperationError", "internal error: unexpected result")
}

// ---------------------------------------------------------------------------
// Argument conversion

func (s *subtleState) keyArg(c *Call, i int) *cryptoKey {
	k := s.keyOf(c.Arg(i))
	if k == nil {
		c.Throw(TypeErr("Failed to execute '%s' on 'SubtleCrypto': parameter %d is not of type 'CryptoKey'.", s.method, i+1))
	}
	return k
}

// bufferArg checks that argument i is a BufferSource (WebIDL conversion)
// and returns it; its bytes are copied later with bytesOf, after the
// algorithm is normalized, as the specification orders the steps (a
// getter on the algorithm may alter or detach the buffer).
func (s *subtleState) bufferArg(c *Call, i int) js.Value {
	v := c.Arg(i)
	if !s.w.IsBufferSource(v) {
		c.Throw(TypeErr("Failed to execute '%s' on 'SubtleCrypto': The provided value is not of type '(ArrayBuffer or ArrayBufferView)'.", s.method))
	}
	return v
}

// bytesOf copies the bytes of a BufferSource checked by bufferArg (empty
// when detached).
func (s *subtleState) bytesOf(v js.Value) []byte {
	b, _, _ := s.w.BytesOf(v)
	if b == nil {
		b = []byte{}
	}
	return b
}

func (s *subtleState) usagesArg(c *Call, i int) keyUsages {
	var u keyUsages
	v := c.Arg(i)
	if !v.IsObject() {
		c.Throw(TypeErr("Failed to execute '%s' on 'SubtleCrypto': The provided value cannot be converted to a sequence.", s.method))
	}
	c.iterate(v, 1<<16, func(x js.Value) {
		str := s.w.toStr(x)
		b, ok := usageBit(str)
		if !ok {
			c.Throw(TypeErr("Failed to execute '%s' on 'SubtleCrypto': Invalid keyUsages argument", s.method))
		}
		u |= b
	})
	return u
}

// formatArg converts a KeyFormat. "raw-secret" and "raw-public" (from the
// Modern Algorithms draft that Chromium ships) are "raw" restricted to
// secret or public keys; "raw-private" and "raw-seed" are accepted but no
// supported algorithm uses them.
func (s *subtleState) formatArg(c *Call, i int) string {
	f := c.Str(i)
	switch f {
	case "raw", "spki", "pkcs8", "jwk", "raw-secret", "raw-public", "raw-private", "raw-seed":
		return f
	}
	c.Throw(TypeErr("Failed to execute '%s' on 'SubtleCrypto': Invalid keyFormat argument: %s", s.method, f))
	return ""
}

// enforceRangeArg converts an [EnforceRange] unsigned long argument.
func (s *subtleState) enforceRangeArg(v js.Value, name string) uint32 {
	f := s.w.toNum(v)
	if math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) < 0 || math.Trunc(f) > math.MaxUint32 {
		panic(throwSignal{TypeErr("Failed to execute '%s' on 'SubtleCrypto': Value is outside the 'unsigned long' value range.", s.method)})
	}
	return uint32(math.Trunc(f))
}

func (s *subtleState) need(c *Call, n int) {
	if len(c.Args) < n {
		c.Throw(TypeErr("Failed to execute '%s' on 'SubtleCrypto': %d arguments required, but only %d present.", s.method, n, len(c.Args)))
	}
}

// canUse is Chromium's synchronous key check (CanBeUsedForAlgorithm).
func canUse(p *algParams, k *cryptoKey, usage keyUsages) error {
	if p.name != k.alg.name {
		return DOMErr("InvalidAccessError", "key.algorithm does not match that of operation")
	}
	if !k.usages.has(usage) {
		return DOMErr("InvalidAccessError", "key.usages does not permit this operation")
	}
	return nil
}

// checkUsable fails with SyntaxError for a secret or private key without
// usages.
func checkUsable(k *cryptoKey) error {
	if (k.typ == keySecret || k.typ == keyPrivate) && k.usages == 0 {
		return DOMErr("SyntaxError", "Usages cannot be empty when creating a key.")
	}
	return nil
}

// ---------------------------------------------------------------------------
// Methods

// algHeldBytes estimates the Go memory held by normalized algorithm
// parameter buffers so off-thread crypto jobs account for them in netBudget.
func algHeldBytes(p *algParams) int64 {
	if p == nil {
		return 0
	}
	n := int64(len(p.iv) + len(p.additionalData) + len(p.counter) + len(p.label) +
		len(p.salt) + len(p.info) + len(p.publicExponent) +
		len(p.functionName) + len(p.customization) + len(p.context))
	if p.outputLength > 0 {
		n += int64(p.outputLength+7) / 8
	}
	return n
}

func (s *subtleState) encryptDecrypt(c *Call, enc bool) js.Value {
	s.need(c, 3)
	key := s.keyArg(c, 1)
	dv := s.bufferArg(c, 2)
	op, use := opDecrypt, useDecrypt
	if enc {
		op, use = opEncrypt, useEncrypt
	}
	p := s.normalize(c, c.Arg(0), op)
	data := s.bytesOf(dv)
	c.Check(canUse(p, key, use))
	held := 2*int64(len(data)) + algHeldBytes(p)
	return s.runN(opMode(p.name, key, len(data)), held, func(ctx context.Context) (any, error) {
		if enc {
			return doEncrypt(p, key, data)
		}
		return doDecrypt(p, key, data)
	})
}

func (s *subtleState) sign(c *Call) js.Value {
	s.need(c, 3)
	key := s.keyArg(c, 1)
	dv := s.bufferArg(c, 2)
	p := s.normalize(c, c.Arg(0), opSign)
	data := s.bytesOf(dv)
	c.Check(canUse(p, key, useSign))
	return s.runN(outMode(opMode(p.name, key, len(data)), p), int64(len(data))+algHeldBytes(p), func(ctx context.Context) (any, error) { return doSign(p, key, data) })
}

func (s *subtleState) verify(c *Call) js.Value {
	s.need(c, 4)
	key := s.keyArg(c, 1)
	sv := s.bufferArg(c, 2)
	dv := s.bufferArg(c, 3)
	p := s.normalize(c, c.Arg(0), opVerify)
	sig := s.bytesOf(sv)
	data := s.bytesOf(dv)
	c.Check(canUse(p, key, useVerify))
	return s.runN(outMode(opMode(p.name, key, len(data)), p), int64(len(data)+len(sig))+algHeldBytes(p), func(ctx context.Context) (any, error) {
		return doVerify(p, key, sig, data)
	})
}

func (s *subtleState) digest(c *Call) js.Value {
	s.need(c, 2)
	dv := s.bufferArg(c, 1)
	p := s.normalize(c, c.Arg(0), opDigest)
	data := s.bytesOf(dv)
	return s.runN(outMode(dataMode(len(data)), p), int64(len(data))+algHeldBytes(p), func(ctx context.Context) (any, error) { return doDigest(p, data) })
}

func (s *subtleState) generateKey(c *Call) js.Value {
	s.need(c, 3)
	alg := c.Arg(0)
	extractable := c.Bool(1)
	usages := s.usagesArg(c, 2)
	p := s.normalize(c, alg, opGenerate)
	mode := modeSync
	if isRSA(p.name) {
		mode = modeHeavy
	}
	return s.runN(mode, algHeldBytes(p), func(ctx context.Context) (any, error) {
		res, err := doGenerate(p, extractable, usages)
		if err != nil {
			return nil, err
		}
		switch r := res.(type) {
		case *cryptoKey:
			if err := checkUsable(r); err != nil {
				return nil, err
			}
		case keyPair:
			if err := checkUsable(r.priv); err != nil {
				return nil, err
			}
		}
		return res, nil
	})
}

func (s *subtleState) deriveKey(c *Call) js.Value {
	s.need(c, 5)
	alg := c.Arg(0)
	base := s.keyArg(c, 1)
	derived := c.Arg(2)
	extractable := c.Bool(3)
	usages := s.usagesArg(c, 4)
	p := s.normalize(c, alg, opDerive)
	imp := s.normalize(c, derived, opImport)
	kl := s.normalize(c, derived, opKeyLength)
	c.Check(canUse(p, base, useDeriveKey))
	return s.runN(deriveMode(p), algHeldBytes(p)+int64(len(base.secret)), func(ctx context.Context) (any, error) {
		n, has, err := keyLength(kl)
		if err != nil {
			return nil, err
		}
		secret, err := doDeriveBits(ctx, p, base, n, has)
		if err != nil {
			return nil, err
		}
		k, err := doImport(imp, "raw-secret", secret, nil, extractable, usages)
		if err != nil {
			return nil, err
		}
		if err := checkUsable(k); err != nil {
			return nil, err
		}
		return k, nil
	})
}

func (s *subtleState) deriveBits(c *Call) js.Value {
	s.need(c, 2)
	alg := c.Arg(0)
	base := s.keyArg(c, 1)
	n, has := 0, false
	if lv := c.Arg(2); !lv.IsNullish() {
		n, has = int(s.enforceRangeArg(lv, "length")), true
	}
	p := s.normalize(c, alg, opDerive)
	c.Check(canUse(p, base, useDeriveBits))
	held := algHeldBytes(p) + int64(len(base.secret))
	if has && n > 0 {
		held += int64(n+7) / 8
	}
	return s.runN(deriveMode(p), held, func(ctx context.Context) (any, error) { return doDeriveBits(ctx, p, base, n, has) })
}

// keyData is the converted importKey keyData argument: the
// (BufferSource or JsonWebKey) union, converted when the method is called
// (a JWK's members are read then); the bytes of a BufferSource are copied
// by keyBytes after normalization.
type keyData struct {
	buf js.Value // BufferSource, or undefined
	jwk *jwkKey  // JsonWebKey, or nil
}

func (s *subtleState) keyDataArg(c *Call, v js.Value) keyData {
	if s.w.IsBufferSource(v) {
		return keyData{buf: v}
	}
	if !v.IsNullish() && !v.IsObject() {
		c.Throw(TypeErr("Failed to execute '%s' on 'SubtleCrypto': The provided value is not of type '(ArrayBuffer or ArrayBufferView or JsonWebKey)'.", s.method))
	}
	return keyData{buf: js.Undefined, jwk: s.jwkFromJS(c, v)}
}

// keyBytes checks keyData against format (TypeError) and copies the bytes.
func (s *subtleState) keyBytes(c *Call, format string, kd keyData) ([]byte, *jwkKey) {
	if format == "jwk" {
		if kd.jwk == nil {
			c.Throw(TypeErr("Failed to execute '%s' on 'SubtleCrypto': Key data must be an object for JWK import", s.method))
		}
		return nil, kd.jwk
	}
	if kd.jwk != nil {
		c.Throw(TypeErr("Failed to execute '%s' on 'SubtleCrypto': Key data must be a BufferSource for non-JWK formats", s.method))
	}
	return s.bytesOf(kd.buf), nil
}

func (s *subtleState) importKey(c *Call) js.Value {
	s.need(c, 5)
	format := s.formatArg(c, 0)
	kd := s.keyDataArg(c, c.Arg(1))
	alg := c.Arg(2)
	extractable := c.Bool(3)
	usages := s.usagesArg(c, 4)
	p := s.normalize(c, alg, opImport)
	data, jwk := s.keyBytes(c, format, kd)
	return s.runN(importMode(p.name, data, jwk), int64(len(data))+algHeldBytes(p), func(ctx context.Context) (any, error) {
		k, err := doImport(p, format, data, jwk, extractable, usages)
		if err != nil {
			return nil, err
		}
		if err := checkUsable(k); err != nil {
			return nil, err
		}
		return k, nil
	})
}

func (s *subtleState) exportKey(c *Call) js.Value {
	s.need(c, 2)
	format := s.formatArg(c, 0)
	key := s.keyArg(c, 1)
	if key.alg.name == algHKDF || key.alg.name == algPBKDF2 {
		c.Throw(DOMErr("NotSupportedError", s.prefix()+key.alg.name+": Unsupported operation: exportKey"))
	}
	if !key.extractable {
		c.Throw(DOMErr("InvalidAccessError", s.prefix()+"key is not extractable"))
	}
	return s.run(modeSync, func(ctx context.Context) (any, error) { return doExport(format, key) })
}

// normalizeWrap normalizes for op, falling back to fallback when the
// algorithm does not support op (NotSupportedError).
func (s *subtleState) normalizeWrap(c *Call, alg js.Value, op, fallback string) *algParams {
	var p *algParams
	func() {
		defer func() {
			if r := recover(); r != nil {
				if ts, ok := r.(throwSignal); ok {
					var de *dom.DOMException
					if errors.As(ts.err, &de) && de.Name == "NotSupportedError" {
						return
					}
				}
				panic(r)
			}
		}()
		p = s.normalize(c, alg, op)
	}()
	if p == nil {
		p = s.normalize(c, alg, fallback)
	}
	return p
}

func (s *subtleState) wrapKey(c *Call) js.Value {
	s.need(c, 4)
	format := s.formatArg(c, 0)
	key := s.keyArg(c, 1)
	wk := s.keyArg(c, 2)
	p := s.normalizeWrap(c, c.Arg(3), opWrap, opEncrypt)
	c.Check(canUse(p, wk, useWrapKey))
	if key.alg.name == algHKDF || key.alg.name == algPBKDF2 {
		c.Throw(DOMErr("NotSupportedError", s.prefix()+key.alg.name+": Unsupported operation: exportKey"))
	}
	if !key.extractable {
		c.Throw(DOMErr("InvalidAccessError", s.prefix()+"key is not extractable"))
	}
	return s.runN(opMode(p.name, wk, 0), algHeldBytes(p), func(ctx context.Context) (any, error) {
		ex, err := doExport(format, key)
		if err != nil {
			return nil, err
		}
		var b []byte
		switch x := ex.(type) {
		case []byte:
			b = x
		case jwkJSON:
			b = x
		}
		if p.name == algAESKW {
			return aesKWWrap(wk.secret, b)
		}
		return doEncrypt(p, wk, b)
	})
}

func (s *subtleState) unwrapKey(c *Call) js.Value {
	s.need(c, 7)
	format := s.formatArg(c, 0)
	wv := s.bufferArg(c, 1)
	uk := s.keyArg(c, 2)
	ua := c.Arg(3)
	ka := c.Arg(4)
	extractable := c.Bool(5)
	usages := s.usagesArg(c, 6)
	p := s.normalizeWrap(c, ua, opUnwrap, opDecrypt)
	imp := s.normalize(c, ka, opImport)
	wrapped := s.bytesOf(wv)
	c.Check(canUse(p, uk, useUnwrapKey))
	mode := opMode(p.name, uk, len(wrapped))
	if importMode(imp.name, wrapped, nil) == modeHeavy {
		mode = modeHeavy
	}
	return s.runN(mode, 2*int64(len(wrapped))+algHeldBytes(p), func(ctx context.Context) (any, error) {
		var b []byte
		var err error
		if p.name == algAESKW {
			b, err = aesKWUnwrap(uk.secret, wrapped)
		} else {
			b, err = doDecrypt(p, uk, wrapped)
		}
		if err != nil {
			return nil, err
		}
		var jwk *jwkKey
		if format == "jwk" {
			if jwk, err = parseJWKBytes(b); err != nil {
				return nil, err
			}
			b = nil
		}
		k, err := doImport(imp, format, b, jwk, extractable, usages)
		if err != nil {
			return nil, err
		}
		if err := checkUsable(k); err != nil {
			return nil, err
		}
		return k, nil
	})
}

// getPublicKey (Modern Algorithms draft, shipped by Chromium) returns the
// public key of a private key.
func (s *subtleState) getPublicKey(c *Call) js.Value {
	s.need(c, 2)
	key := s.keyArg(c, 0)
	usages := s.usagesArg(c, 1)
	if !canDerivePublic(key.alg.name) {
		c.Throw(DOMErr("NotSupportedError", s.prefix()+"getPublicKey can only be called with keys from an asymmetric algorithm"))
	}
	if key.typ != keyPrivate {
		c.Throw(DOMErr("InvalidAccessError", s.prefix()+"key must be a private key"))
	}
	return s.run(modeSync, func(ctx context.Context) (any, error) {
		if !usages.only(publicUsageMask(key.alg.name)) {
			return nil, errBadUsages
		}
		return publicKeyOf(key, usages), nil
	})
}

// canDerivePublic reports whether getPublicKey supports keys of alg.
func canDerivePublic(alg string) bool {
	switch alg {
	case algRSASSA, algRSAPSS, algRSAOAEP, algECDSA, algECDH, algEd25519, algX25519:
		return true
	}
	return pqAlgs[alg] != nil
}

// publicUsageMask is the set of usages a public key of alg may have.
func publicUsageMask(alg string) keyUsages {
	if a := pqAlgs[alg]; a != nil {
		m, _ := pqUsageMasks(a)
		return m
	}
	if isRSA(alg) {
		m, _ := rsaUsageMasks(alg)
		return m
	}
	m, _ := ecUsageMasks(alg)
	return m
}

// publicKeyOf returns the public key of a private key (extractable, with
// usages).
func publicKeyOf(key *cryptoKey, usages keyUsages) *cryptoKey {
	pk := *key
	pk.typ, pk.extractable, pk.usages = keyPublic, true, usages
	pk.rsaPriv, pk.ecPriv, pk.xPriv, pk.edPriv = nil, nil, nil, nil
	if key.pq != nil {
		pk.pq = key.pq.publicOnly()
	}
	return &pk
}

// ---------------------------------------------------------------------------
// Encapsulation (Modern Algorithms draft): ML-KEM and the hybrid KEMs.

func (s *subtleState) encapsulateKey(c *Call) js.Value {
	s.need(c, 5)
	key := s.keyArg(c, 1)
	sharedAlg := c.Arg(2)
	extractable := c.Bool(3)
	usages := s.usagesArg(c, 4)
	p := s.normalize(c, c.Arg(0), opEncap)
	imp := s.normalize(c, sharedAlg, opImport)
	c.Check(canUse(p, key, useEncapsulateKey))
	return s.run(modeSync, func(ctx context.Context) (any, error) {
		e, err := kemEncapsulate(key)
		if err != nil {
			return nil, err
		}
		k, err := doImport(imp, "raw-secret", e.sharedKey, nil, extractable, usages)
		if err != nil {
			return nil, err
		}
		if err := checkUsable(k); err != nil {
			return nil, err
		}
		return encapsulatedKey{k, e.ciphertext}, nil
	})
}

func (s *subtleState) encapsulateBits(c *Call) js.Value {
	s.need(c, 2)
	key := s.keyArg(c, 1)
	p := s.normalize(c, c.Arg(0), opEncap)
	c.Check(canUse(p, key, useEncapsulateBits))
	return s.run(modeSync, func(ctx context.Context) (any, error) { return kemEncapsulate(key) })
}

func (s *subtleState) decapsulateKey(c *Call) js.Value {
	s.need(c, 6)
	key := s.keyArg(c, 1)
	cv := s.bufferArg(c, 2)
	sharedAlg := c.Arg(3)
	extractable := c.Bool(4)
	usages := s.usagesArg(c, 5)
	p := s.normalize(c, c.Arg(0), opDecap)
	imp := s.normalize(c, sharedAlg, opImport)
	ct := s.bytesOf(cv)
	c.Check(canUse(p, key, useDecapsulateKey))
	return s.run(modeSync, func(ctx context.Context) (any, error) {
		ss, err := kemDecapsulate(key, ct)
		if err != nil {
			return nil, err
		}
		k, err := doImport(imp, "raw-secret", ss, nil, extractable, usages)
		if err != nil {
			return nil, err
		}
		if err := checkUsable(k); err != nil {
			return nil, err
		}
		return k, nil
	})
}

func (s *subtleState) decapsulateBits(c *Call) js.Value {
	s.need(c, 3)
	key := s.keyArg(c, 1)
	cv := s.bufferArg(c, 2)
	p := s.normalize(c, c.Arg(0), opDecap)
	ct := s.bytesOf(cv)
	c.Check(canUse(p, key, useDecapsulateBits))
	return s.run(modeSync, func(ctx context.Context) (any, error) { return kemDecapsulate(key, ct) })
}

func isRSA(alg string) bool { return alg == algRSASSA || alg == algRSAPSS || alg == algRSAOAEP }

// opMode is the mode of an operation with key under alg on n bytes.
func opMode(alg string, k *cryptoKey, n int) cryptoMode {
	if isRSA(alg) && k.alg.modulusLength >= 4096 {
		return modeHeavy
	}
	return dataMode(n)
}

// outMode moves an operation with a large cSHAKE/KMAC output off the
// event loop.
func outMode(m cryptoMode, p *algParams) cryptoMode {
	if m == modeSync && p.outputLength/8 > 1<<20 {
		return modeFIFO
	}
	return m
}

// importMode is the mode of importing a key (big RSA keys are heavy).
func importMode(alg string, data []byte, jwk *jwkKey) cryptoMode {
	if isRSA(alg) && (len(data) > 1200 || (jwk != nil && len(jwk.N) > 700)) {
		return modeHeavy
	}
	return modeSync
}

// deriveMode: PBKDF2 always completes asynchronously (as in Chromium),
// on the heavy queue for large iteration counts.
func deriveMode(p *algParams) cryptoMode {
	if p.name != algPBKDF2 {
		return modeSync
	}
	if p.iterations > 100000 {
		return modeHeavy
	}
	return modeFIFO
}

// prefix is Chromium's message prefix for errors raised by the binding.
func (s *subtleState) prefix() string {
	return "Failed to execute '" + s.method + "' on 'SubtleCrypto': "
}
