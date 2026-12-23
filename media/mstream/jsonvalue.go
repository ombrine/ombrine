package mstream

import (
	"math"
	"strconv"
	"strings"
)

// ValueOf returns a Value over decoded JSON (map[string]any, []any,
// float64, string, bool, nil), with JS conversion rules; for tests and
// tools that feed constraints without a JS runtime.
func ValueOf(v any) Value { return jv{normNum(v)} }

// normNum turns Go integers into float64 (JSON numbers).
func normNum(v any) any {
	switch x := v.(type) {
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case int32:
		return float64(x)
	case float32:
		return float64(x)
	}
	return v
}

// jv is the Value of ValueOf.
type jv struct{ v any }

func (j jv) Kind() ValueKind {
	switch j.v.(type) {
	case nil:
		return VNull
	case bool:
		return VBool
	case float64:
		return VNumber
	case string:
		return VString
	case []any:
		return VArray
	case map[string]any:
		return VObject
	case undef:
		return VUndefined
	}
	return VUndefined
}

type undef struct{}

func (j jv) Bool() bool {
	switch x := j.v.(type) {
	case bool:
		return x
	case float64:
		return x != 0 && !math.IsNaN(x)
	case string:
		return x != ""
	case nil, undef:
		return false
	}
	return true
}

func (j jv) Num() float64 {
	switch x := j.v.(type) {
	case bool:
		if x {
			return 1
		}
		return 0
	case float64:
		return x
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return math.NaN()
		}
		return f
	case nil:
		return 0
	}
	return math.NaN()
}

func (j jv) Str() string {
	switch x := j.v.(type) {
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case nil:
		return "null"
	case undef:
		return "undefined"
	}
	return "[object Object]"
}

func (j jv) Get(name string) Value {
	if m, ok := j.v.(map[string]any); ok {
		if v, ok := m[name]; ok {
			return jv{normNum(v)}
		}
	}
	return jv{undef{}}
}

func (j jv) Len() int {
	if a, ok := j.v.([]any); ok {
		return len(a)
	}
	return 0
}

func (j jv) Index(i int) Value {
	if a, ok := j.v.([]any); ok && i >= 0 && i < len(a) {
		return jv{normNum(a[i])}
	}
	return jv{undef{}}
}
