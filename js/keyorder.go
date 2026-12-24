package js

import (
	"sort"
	"strings"
	"sync"
)

// Registered property orders.
//
// Script can observe the order of an object's own string keys
// (Object.getOwnPropertyNames, Reflect.ownKeys, for-in). For the global
// object and the prototypes of host interfaces it is the order in which
// the embedder happened to define them, which need not be the order of
// the browser it means to be compatible with. An embedder may register
// an order per interface (and one for the global object); the keys it
// names are listed in that order, before the others, which keep their
// definition order.

var keyOrders struct {
	mu     sync.Mutex
	src    map[string]string
	parsed map[string]map[string]int32
}

// GlobalKeyOrder is the RegisterKeyOrder name of the global object's
// order.
const GlobalKeyOrder = "#global"

// RegisterKeyOrder registers order (space-separated property names) for
// the prototypes of the host classes named name (and, with
// GlobalKeyOrder, for global objects that UseKeyOrder). It applies to
// every runtime of the process; register before creating runtimes.
func RegisterKeyOrder(name, order string) {
	keyOrders.mu.Lock()
	defer keyOrders.mu.Unlock()
	if keyOrders.src == nil {
		keyOrders.src = map[string]string{}
	}
	keyOrders.src[name] = order
	delete(keyOrders.parsed, name)
}

// keyOrderFor returns the ranks of the registered order of name (nil if
// none).
func keyOrderFor(name string) map[string]int32 {
	keyOrders.mu.Lock()
	defer keyOrders.mu.Unlock()
	if m, ok := keyOrders.parsed[name]; ok {
		return m
	}
	var m map[string]int32
	if s, ok := keyOrders.src[name]; ok {
		f := strings.Fields(s)
		m = make(map[string]int32, len(f))
		for i, k := range f {
			if _, dup := m[k]; !dup {
				m[k] = int32(i)
			}
		}
	}
	if keyOrders.parsed == nil {
		keyOrders.parsed = map[string]map[string]int32{}
	}
	keyOrders.parsed[name] = m
	return m
}

// UseKeyOrder makes the global object list its string keys in the order
// registered as GlobalKeyOrder.
func (rt *Runtime) UseKeyOrder() {
	rt.global.flags |= ofKeyOrder
}

// keyOrderName is the registered order that applies to o: for a host
// prototype (ofCtorLast), its class's while its "constructor" is still
// the class constructor; else (a global object) the global object's.
func (o *Object) keyOrderName() string {
	if o.flags&ofCtorLast == 0 {
		return GlobalKeyOrder
	}
	if s := o.shape.lookup(wkey("constructor")); s >= 0 && o.shape.props[s].flags&pAccessor == 0 {
		if c := o.slots[s]; c.kind == KindObject {
			if fd := c.obj().fn; fd != nil && fd.hostClass != nil && fd.hostClass.proto == o {
				return fd.hostClass.def.Name
			}
		}
	}
	return ""
}

// applyKeyOrder sorts keys (o's own string keys, in definition order) by
// o's registered order; keys it does not name go last, in their order.
func (o *Object) applyKeyOrder(keys []PropertyKey) {
	name := o.keyOrderName()
	if name == "" || len(keys) < 2 {
		return
	}
	m := keyOrderFor(name)
	if m == nil {
		return
	}
	n := int32(len(m))
	rank := make([]int32, len(keys))
	for i, k := range keys {
		if r, ok := m[k.name]; ok {
			rank[i] = r
		} else {
			rank[i] = n + int32(i)
		}
	}
	sort.Sort(byRank{keys, rank})
}

type byRank struct {
	k []PropertyKey
	r []int32
}

func (b byRank) Len() int           { return len(b.k) }
func (b byRank) Less(i, j int) bool { return b.r[i] < b.r[j] }
func (b byRank) Swap(i, j int) {
	b.k[i], b.k[j] = b.k[j], b.k[i]
	b.r[i], b.r[j] = b.r[j], b.r[i]
}
