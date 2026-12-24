package webapi

// Chromium's built-in AI APIs without a model: Summarizer, Translator,
// LanguageDetector and LanguageModel, the ones Chromium 156 exposes on
// desktop ([SecureContext], windows only). This browser has no on-device
// model and downloads none, so it answers as Chromium does on a device
// that cannot run one: the static availability() validates its options
// as Chromium does, then resolves "unavailable"; create() validates its
// options, rejects with the signal's abort, then with Chromium's
// NotAllowedError when the Permissions Policy feature is disabled (frames
// without allow=), else with Chromium's NotSupportedError for an
// unavailable model. No instance is ever created, so the prototype
// members (summarize, prompt, ...) are never reachable (ifaceShell).

import (
	"errors"

	"browser/js"
)

// aiAPI describes one of these interfaces.
type aiAPI struct {
	name, parent string
	feature      string // Permissions Policy feature
	length       int    // availability() and create() lengths
	members      string // prototype members (ifaceShell form), Chromium's order
	// core validates the Create*CoreOptions dictionary; create adds the
	// members of the create options dictionary.
	core func(c *Call, o *js.Object, pfx string) []string
	// createDict is the create options dictionary name.
	createDict string
	// unavailable is the create() rejection message for an unavailable
	// model.
	unavailable string
}

const aiNoModel = "The device is unable to create a session to run the model. Please check the result of availability() first."

var aiAPIs = []aiAPI{
	{name: "Summarizer", feature: "summarizer", createDict: "SummarizerCreateOptions", unavailable: aiNoModel,
		members: "sharedContext:g type:g format:g length:g expectedInputLanguages:g expectedContextLanguages:g outputLanguage:g inputQuota:g destroy:m0 measureInputUsage:p1 summarize:p1 summarizeStreaming:m1",
		core: func(c *Call, o *js.Object, pfx string) []string {
			const d = "SummarizerCreateCoreOptions"
			langs := aiLangs(c, o, pfx, d, "expectedContextLanguages")
			langs = append(langs, aiLangs(c, o, pfx, d, "expectedInputLanguages")...)
			aiEnum(c, o, pfx, d, "format", "SummarizerFormat", "plain-text", "markdown")
			aiEnum(c, o, pfx, d, "length", "SummarizerLength", "short", "medium", "long")
			if v := member(c, o, "outputLanguage"); !v.IsUndefined() {
				langs = append(langs, c.W.toStr(v))
			}
			aiEnum(c, o, pfx, d, "type", "SummarizerType", "tldr", "teaser", "key-points", "headline")
			return langs
		}},
	{name: "Translator", feature: "translator", length: 1, createDict: "TranslatorCreateOptions",
		unavailable: "Unable to create translator for the given source and target language.",
		members:     "inputQuota:g sourceLanguage:g targetLanguage:g destroy:m0 measureInputUsage:p1 translate:p1 translateStreaming:m1",
		core: func(c *Call, o *js.Object, pfx string) []string {
			const d = "TranslatorCreateCoreOptions"
			src := c.W.toStr(required(c, o, "sourceLanguage", pfx, d))
			dst := c.W.toStr(required(c, o, "targetLanguage", pfx, d))
			return []string{src, dst}
		}},
	{name: "LanguageDetector", feature: "language-detector", createDict: "LanguageDetectorCreateOptions", unavailable: aiNoModel,
		members: "expectedInputLanguages:g inputQuota:g destroy:m0 detect:p1 measureInputUsage:p1",
		core: func(c *Call, o *js.Object, pfx string) []string {
			return aiLangs(c, o, pfx, "LanguageDetectorCreateCoreOptions", "expectedInputLanguages")
		}},
	{name: "LanguageModel", parent: "EventTarget", feature: "language-model", createDict: "LanguageModelCreateOptions", unavailable: aiNoModel,
		members: "contextUsage:g contextWindow:g oncontextoverflow:h append:p1 clone:p0 destroy:m0 measureContextUsage:p1 prompt:p1 promptStreaming:m1",
		core: func(c *Call, o *js.Object, pfx string) []string {
			const d = "LanguageModelCreateCoreOptions"
			var langs []string
			for _, k := range []string{"expectedInputs", "expectedOutputs"} {
				v := member(c, o, k)
				if v.IsUndefined() {
					continue
				}
				in := pfx + "Failed to read the '" + k + "' property from '" + d + "': "
				if v.Object() == nil {
					c.TypeError("%s", in+"The provided value cannot be converted to a sequence.")
				}
				c.iterate(v, 1024, func(x js.Value) {
					e := x.Object()
					if e == nil && !x.IsNullish() {
						c.TypeError("%s", in+"The provided value is not of type 'LanguageModelExpected'.")
					}
					langs = append(langs, aiLangs(c, e, in, "LanguageModelExpected", "languages")...)
					t := member(c, e, "type")
					if t.IsUndefined() {
						c.TypeError("%s", in+"Failed to read the 'type' property from 'LanguageModelExpected': Required member is undefined.")
					}
					switch s := c.W.toStr(t); s {
					case "text", "image", "audio":
					default:
						c.TypeError("%s", in+"Failed to read the 'type' property from 'LanguageModelExpected': The provided value '"+s+"' is not a valid enum value of type LanguageModelMessageType.")
					}
				})
			}
			return langs
		}},
}

// aiLangs reads a sequence<DOMString> member of language tags.
func aiLangs(c *Call, o *js.Object, pfx, dict, key string) []string {
	v := member(c, o, key)
	if v.IsUndefined() {
		return nil
	}
	if v.Object() == nil {
		c.TypeError("%sFailed to read the '%s' property from '%s': The provided value cannot be converted to a sequence.", pfx, key, dict)
	}
	var out []string
	c.iterate(v, 1024, func(x js.Value) { out = append(out, c.W.toStr(x)) })
	return out
}

// aiEnum reads an enumeration member.
func aiEnum(c *Call, o *js.Object, pfx, dict, key, enum string, values ...string) {
	v := member(c, o, key)
	if v.IsUndefined() {
		return
	}
	s := c.W.toStr(v)
	for _, x := range values {
		if s == x {
			return
		}
	}
	c.TypeError("%sFailed to read the '%s' property from '%s': The provided value '%s' is not a valid enum value of type %s.", pfx, key, dict, s, enum)
}

// wellFormedLangTag reports whether s is a well-formed BCP 47 language
// tag (alphanumeric subtags of 1 to 8 characters, a 2 to 8 letter
// language subtag first), which Chromium requires of these options.
func wellFormedLangTag(s string) bool {
	if s == "" || len(s) > 256 {
		return false
	}
	first := true
	n := 0
	alpha := true
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == '-' {
			if n < 1 || n > 8 || first && (n < 2 || !alpha) {
				return false
			}
			first, n, alpha = false, 0, true
			continue
		}
		ch := s[i] | 0x20
		switch {
		case ch >= 'a' && ch <= 'z':
		case s[i] >= '0' && s[i] <= '9':
			alpha = false
		default:
			return false
		}
		n++
	}
	return true
}

// staticPromise adds a static promise-returning operation: exceptions
// reject the returned promise.
func (w *Window) staticPromise(cl *Class, name string, length int, fn Fn) {
	// defined without the binding's arity check, which would throw: the
	// operation checks its arguments itself
	cl.defineOp(cl.Ctor(), name, length, w.wrapFn(cl.Name+"."+name, func(c *Call) (ret js.Value) {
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
		return fn(c)
	}))
}

// Stub: reports unavailable as Chromium does without an on-device model:
// availability() resolves "unavailable", create() rejects. A real
// implementation needs an on-device model (download, storage, execution),
// language packs and a privacy review; see webapi/TODO.md.
func (w *Window) installBuiltinAI() {
	if w.wk != nil || w.doc == nil || !w.secureContext() {
		return
	}
	for i := range aiAPIs {
		api := &aiAPIs[i]
		if w.classes[api.name] != nil {
			continue
		}
		cl := w.DefineClass(api.name, api.parent, nil, 0)
		w.defineShellMembers(cl, api.members)
		// options validates the options argument; it returns the create
		// options dictionary object (nil when absent).
		options := func(c *Call, op string, create bool) *js.Object {
			pfx := "Failed to execute '" + op + "' on '" + api.name + "': "
			if len(c.Args) < api.length {
				c.TypeError("%s%d argument required, but only %d present.", pfx, api.length, len(c.Args))
			}
			dict := api.name + "CreateCoreOptions"
			if create {
				dict = api.createDict
			}
			if api.length > 0 && c.Arg(0).IsNull() {
				// a dictionary with required members accepts no null
				c.TypeError("%sThe provided value is not of type '%s'.", pfx, dict)
			}
			o := dictObj(c, c.Arg(0), pfx, dict)
			langs := api.core(c, o, pfx)
			if create {
				if v := member(c, o, "monitor"); !v.IsUndefined() && !v.IsCallable() {
					c.TypeError("%sFailed to read the 'monitor' property from '%s': The given value is not a function.", pfx, api.createDict)
				}
				if api.name == "Summarizer" {
					if v := member(c, o, "sharedContext"); !v.IsUndefined() {
						w.toStr(v)
					}
				}
				if v := member(c, o, "signal"); !v.IsUndefined() {
					s, ok := w.abortSignalOf(v)
					if !ok {
						c.TypeError("%sFailed to read the 'signal' property from '%s': Failed to convert value to 'AbortSignal'.", pfx, api.createDict)
					}
					if s.Aborted {
						c.DOMError("AbortError", pfx+"signal is aborted without reason")
					}
				}
			}
			for _, l := range langs {
				if !wellFormedLangTag(l) {
					c.RangeError("%sInvalid language tag: %s", pfx, l)
				}
			}
			return o
		}
		w.staticPromise(cl, "availability", api.length, func(c *Call) js.Value {
			options(c, "availability", false)
			return w.ResolvedPromise(Str("unavailable"))
		})
		w.staticPromise(cl, "create", api.length, func(c *Call) js.Value {
			options(c, "create", true)
			// rejected directly: Chromium's messages carry no call context
			if !w.featureEnabled(api.feature) {
				return w.RejectedPromise(DOMErr("NotAllowedError", "Access denied because the Permission Policy is not enabled."))
			}
			return w.RejectedPromise(DOMErr("NotSupportedError", api.unavailable))
		})
	}
}
