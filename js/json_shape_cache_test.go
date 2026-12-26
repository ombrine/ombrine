package js

import (
	"fmt"
	"strings"
	"testing"
)

func buildUniformJSON(n int) string {
	var sb strings.Builder
	sb.WriteByte('[')
	for i := 0; i < n; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `{"id":%d,"name":"item-%d","price":%.2f,"active":true,"category":"books","rating":4.5,"stock":%d,"sku":"SKU-%06d"}`,
			i, i, float64(i)*1.25+0.99, i%50, i)
	}
	sb.WriteByte(']')
	return sb.String()
}

func TestJSONParseShapeCacheCorrectness(t *testing.T) {
	rt := New()
	// Uniform array, mixed shapes, nested objects, __proto__ own property,
	// duplicate keys, array-index keys, unicode keys, empty objects.
	src := `
	(() => {
		const arr = JSON.parse(` + "`" + buildUniformJSON(40) + "`" + `);
		if (arr.length !== 40) throw new Error("len");
		if (arr[39].id !== 39 || arr[39].name !== "item-39" || arr[39].sku !== "SKU-000039") throw new Error("vals");

		// __proto__ must be an own data property, not prototype mutation
		const ps = JSON.parse('[{"__proto__":{"polluted":1},"a":1},{"__proto__":{"polluted":2},"a":2}]');
		if (Object.getPrototypeOf(ps[0]) !== Object.prototype) throw new Error("proto0");
		if (Object.getPrototypeOf(ps[1]) !== Object.prototype) throw new Error("proto1");
		if (ps[1]["__proto__"].polluted !== 2 || ps[1].polluted !== undefined) throw new Error("proto val");

		// Duplicate keys: last wins, must not confuse cached shape
		const dup = JSON.parse('[{"a":1,"b":2},{"a":10,"a":20},{"a":3,"b":4}]');
		if (dup[1].a !== 20 || Object.keys(dup[1]).join(",") !== "a") throw new Error("dup");
		if (dup[2].a !== 3 || dup[2].b !== 4) throw new Error("after dup");

		// Index keys alongside normal keys
		const idx = JSON.parse('[{"0":"z","a":1},{"0":"y","a":2},{"a":3,"b":4}]');
		if (idx[1][0] !== "y" || idx[1].a !== 2) throw new Error("idx");

		// Different key orders keep their own insertion order
		const ord = JSON.parse('[{"a":1,"b":2},{"b":3,"a":4},{"a":5,"b":6},{"b":7,"a":8}]');
		if (Object.keys(ord[0]).join(",") !== "a,b") throw new Error("ord0");
		if (Object.keys(ord[1]).join(",") !== "b,a") throw new Error("ord1");
		if (Object.keys(ord[2]).join(",") !== "a,b") throw new Error("ord2");
		if (Object.keys(ord[3]).join(",") !== "b,a") throw new Error("ord3");

		// Unicode keys
		const uni = JSON.parse('[{"café":1,"日本語":2},{"café":3,"日本語":4}]');
		if (uni[1]["café"] !== 3 || uni[1]["日本語"] !== 4) throw new Error("uni");

		// Wide objects (> shapeLinearMax) and dict objects (> maxShapeTransitions)
		const wide = JSON.parse(` + "`" + buildWideUniformJSON(10) + "`" + `);
		if (wide.length !== 10 || wide[9].k0 !== 9 || wide[9].k15 !== 18) throw new Error("wide");

		// Reviver (track mode)
		const rev = JSON.parse('[{"a":1,"b":2},{"a":3,"b":4}]', (k, v) => k === "a" ? v * 10 : v);
		if (rev[1].a !== 30 || rev[1].b !== 4) throw new Error("rev");

		return "ok";
	})()
	`
	v, err := rt.RunScript("json_shape.js", src)
	if err != nil {
		t.Fatal(err)
	}
	if v.StringValue() != "ok" {
		t.Fatalf("got %q, want ok", v.StringValue())
	}

	// Verify the per-parse shape cache hits on repeated uniform objects and
	// never caches objects with duplicate keys or array-index keys.
	p := jsonParser{rt: rt, s: buildUniformJSON(20)}
	if _, err := p.value(); err != nil {
		t.Fatal(err)
	}
	if p.shapeHits != 19 {
		t.Errorf("uniform array shapeHits = %d, want 19", p.shapeHits)
	}
	p2 := jsonParser{rt: rt, s: `[{"a":1,"b":2},{"c":3,"d":4},{"a":5,"b":6},{"c":7,"d":8}]`}
	if _, err := p2.value(); err != nil {
		t.Fatal(err)
	}
	if p2.shapeHits != 2 {
		t.Errorf("alternating shapes shapeHits = %d, want 2", p2.shapeHits)
	}
	p3 := jsonParser{rt: rt, s: `[{"0":"a","x":1},{"0":"b","x":2},{"a":1,"a":2},{"a":3,"a":4}]`}
	if _, err := p3.value(); err != nil {
		t.Fatal(err)
	}
	if p3.shapeHits != 0 {
		t.Errorf("index/duplicate shapes shapeHits = %d, want 0", p3.shapeHits)
	}
}

func buildWideUniformJSON(n int) string {
	var sb strings.Builder
	sb.WriteByte('[')
	for i := 0; i < n; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `{"k0":%d,"k1":"v%d","k2":true,"k3":null,"k4":1.5,"k5":"a","k6":"b","k7":7,"k8":8,"k9":"c","k10":10,"k11":false,"k12":"d","k13":13,"k14":"e","k15":%d}`,
			i, i, i*2)
	}
	sb.WriteByte(']')
	return sb.String()
}

func BenchmarkJSONParseUniformArray(b *testing.B) {
	b.Run("8keys", func(b *testing.B) {
		rt := New()
		payload := buildUniformJSON(500)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			p := jsonParser{rt: rt, s: payload}
			if _, err := p.value(); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("16keys", func(b *testing.B) {
		rt := New()
		payload := buildWideUniformJSON(500)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			p := jsonParser{rt: rt, s: payload}
			if _, err := p.value(); err != nil {
				b.Fatal(err)
			}
		}
	})
}
