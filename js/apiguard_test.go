package js

import "testing"

// The DefineOwnProperty, PreventExtensions and SetIntegrity entry points
// can run script (proxy traps). An API call nested in them, as when a
// trap reads a property of another realm that reads back into this one,
// used to see the runtime as idle when it returned and reset the record
// of the native call still running: the outer call then panicked (index
// out of range), and the host's entry bookkeeping above it was skipped.
func TestAPIEntryNestedCall(t *testing.T) {
	for _, tc := range []struct {
		name, trap string
		run        func(rt *Runtime, p *Object) error
	}{
		{"DefineOwnProperty", "defineProperty", func(rt *Runtime, p *Object) error {
			_, err := p.DefineOwnProperty(rt, StrKey("y"), PropertyDescriptor{Value: Number(1), HasValue: true, Configurable: true, HasConfigurable: true})
			return err
		}},
		{"PreventExtensions", "preventExtensions", func(rt *Runtime, p *Object) error {
			_, err := p.PreventExtensions(rt)
			return err
		}},
		{"SetIntegrity", "preventExtensions", func(rt *Runtime, p *Object) error {
			_, err := p.SetIntegrity(rt, true)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := New()
			tgt := rt.NewObject()
			calls := 0
			trap := rt.NewFunction(tc.trap, 3, func(rt *Runtime, this Value, args []Value) (Value, error) {
				// a nested entry into the API of the same runtime
				if _, err := tgt.GetWithReceiver(rt, StrKey("x"), tgt.Value()); err != nil {
					return Undefined, err
				}
				calls++
				return Bool(tc.trap == "defineProperty"), nil
			})
			if err := rt.Global().Set(rt, "tgt", tgt.Value()); err != nil {
				t.Fatal(err)
			}
			if err := rt.Global().Set(rt, "trap", trap.Value()); err != nil {
				t.Fatal(err)
			}
			pv, err := rt.RunScript("t.js", "new Proxy(tgt, {"+tc.trap+": trap})")
			if err != nil {
				t.Fatal(err)
			}
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("panic: %v", r)
					}
				}()
				if err := tc.run(rt, pv.Object()); err != nil {
					t.Fatalf("error: %v", err)
				}
			}()
			if calls != 1 {
				t.Errorf("trap ran %d times", calls)
			}
			// the runtime still works afterwards
			if v, err := rt.RunScript("u.js", "[1,2,3].map(function (x) { return x * 2 }).join()"); err != nil || rt.ToGoString(v) != "2,4,6" {
				t.Errorf("after: %v %v", v, err)
			}
		})
	}
}
