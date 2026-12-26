//go:build darwin && !ios

package darwin

// Keychain access for the password store's data key (platform/keyring):
// generic-password items through Security.framework's SecItem API, bound
// with purego like the rest of this package. Query dictionaries are
// NSMutableDictionary objects (toll-free bridged to CFDictionaryRef).

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

const fwSecurity = "/System/Library/Frameworks/Security.framework/Security"

// OSStatus values.
const (
	errSecSuccess       = 0
	errSecItemNotFound  = -25300
	errSecDuplicateItem = -25299
)

// ErrKeychainNotFound is returned by KeychainGet when there is no item.
var ErrKeychainNotFound = errors.New("darwin: keychain item not found")

var (
	secOnce sync.Once
	secErr  error

	secItemAdd          func(attrs uintptr, result *uintptr) int32
	secItemCopyMatching func(query uintptr, result *uintptr) int32
	secItemUpdate       func(query, attrs uintptr) int32
	secItemDelete       func(query uintptr) int32

	kSecClass, kSecClassGenericPassword, kSecAttrService, kSecAttrAccount, kSecAttrLabel uintptr
	kSecValueData, kSecReturnData, kSecMatchLimit, kSecMatchLimitOne, kCFBooleanTrue     uintptr
)

func loadSecurity() error {
	secOnce.Do(func() { secErr = doLoadSecurity() })
	return secErr
}

func doLoadSecurity() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("darwin: binding Security.framework: %v", r)
		}
	}()
	if err := load(); err != nil {
		return err
	}
	sec, err := purego.Dlopen(fwSecurity, purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return fmt.Errorf("darwin: dlopen Security: %w", err)
	}
	cf, err := purego.Dlopen(fwCoreFound, purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return fmt.Errorf("darwin: dlopen CoreFoundation: %w", err)
	}
	var firstErr error
	sym := func(lib uintptr, name string) uintptr {
		if firstErr != nil {
			return 0
		}
		s, err := purego.Dlsym(lib, name)
		if err != nil || s == 0 {
			firstErr = fmt.Errorf("darwin: missing symbol %s: %v", name, err)
			return 0
		}
		return s
	}
	bind := func(fptr any, lib uintptr, name string) {
		if s := sym(lib, name); s != 0 {
			purego.RegisterFunc(fptr, s)
		}
	}
	global := func(lib uintptr, name string) uintptr {
		if s := sym(lib, name); s != 0 {
			return deref(s)
		}
		return 0
	}
	bind(&secItemAdd, sec, "SecItemAdd")
	bind(&secItemCopyMatching, sec, "SecItemCopyMatching")
	bind(&secItemUpdate, sec, "SecItemUpdate")
	bind(&secItemDelete, sec, "SecItemDelete")
	kSecClass = global(sec, "kSecClass")
	kSecClassGenericPassword = global(sec, "kSecClassGenericPassword")
	kSecAttrService = global(sec, "kSecAttrService")
	kSecAttrAccount = global(sec, "kSecAttrAccount")
	kSecAttrLabel = global(sec, "kSecAttrLabel")
	kSecValueData = global(sec, "kSecValueData")
	kSecReturnData = global(sec, "kSecReturnData")
	kSecMatchLimit = global(sec, "kSecMatchLimit")
	kSecMatchLimitOne = global(sec, "kSecMatchLimitOne")
	kCFBooleanTrue = global(cf, "kCFBooleanTrue")
	return firstErr
}

// KeychainAvailable reports whether the Keychain API can be used.
func KeychainAvailable() bool { return loadSecurity() == nil }

// baseQuery returns an autoreleased dictionary selecting the generic
// password (service, account). Must run inside an autorelease pool.
func baseQuery(service, account string) uintptr {
	d := msg(class("NSMutableDictionary"), "dictionary")
	msg(d, "setObject:forKey:", kSecClassGenericPassword, kSecClass)
	msg(d, "setObject:forKey:", nsString(service), kSecAttrService)
	msg(d, "setObject:forKey:", nsString(account), kSecAttrAccount)
	return d
}

func nsData(b []byte) uintptr {
	buf := make([]byte, len(b)+1) // never a nil pointer
	copy(buf, b)
	d := msg(class("NSData"), "dataWithBytes:length:", unsafe.Pointer(&buf[0]), uint64(len(b)))
	for i := range buf {
		buf[i] = 0
	}
	runtime.KeepAlive(buf)
	return d
}

// KeychainSet stores secret as the generic password (service, account),
// replacing an existing item.
func KeychainSet(service, account string, secret []byte) error {
	if err := loadSecurity(); err != nil {
		return err
	}
	var st int32
	withPool(func() {
		q := baseQuery(service, account)
		data := nsData(secret)
		upd := msg(class("NSMutableDictionary"), "dictionary")
		msg(upd, "setObject:forKey:", data, kSecValueData)
		st = secItemUpdate(q, upd)
		if st == errSecItemNotFound {
			msg(q, "setObject:forKey:", data, kSecValueData)
			msg(q, "setObject:forKey:", nsString(service), kSecAttrLabel)
			st = secItemAdd(q, nil)
		}
	})
	if st != errSecSuccess {
		return fmt.Errorf("darwin: keychain write failed (OSStatus %d)", st)
	}
	return nil
}

// KeychainGet returns the generic password (service, account), at most
// limit bytes.
func KeychainGet(service, account string, limit int) ([]byte, error) {
	if err := loadSecurity(); err != nil {
		return nil, err
	}
	var out []byte
	var st int32
	var tooBig bool
	withPool(func() {
		q := baseQuery(service, account)
		msg(q, "setObject:forKey:", kCFBooleanTrue, kSecReturnData)
		msg(q, "setObject:forKey:", kSecMatchLimitOne, kSecMatchLimit)
		var res uintptr
		st = secItemCopyMatching(q, &res)
		if st != errSecSuccess || res == 0 {
			return
		}
		defer cfRelease(res)
		n := int(msg(res, "length"))
		if n < 0 || n > limit {
			tooBig = true
			return
		}
		if n == 0 {
			out = []byte{}
			return
		}
		p := sendPtr(res, sel("bytes"))
		if p == nil {
			return
		}
		out = append([]byte(nil), unsafe.Slice((*byte)(p), n)...)
	})
	switch {
	case st == errSecItemNotFound:
		return nil, ErrKeychainNotFound
	case st != errSecSuccess:
		return nil, fmt.Errorf("darwin: keychain read failed (OSStatus %d)", st)
	case tooBig:
		return nil, errors.New("darwin: keychain item too large")
	case out == nil:
		return nil, errors.New("darwin: keychain returned no data")
	}
	return out, nil
}

// KeychainDelete removes the generic password (service, account).
func KeychainDelete(service, account string) error {
	if err := loadSecurity(); err != nil {
		return err
	}
	var st int32
	withPool(func() { st = secItemDelete(baseQuery(service, account)) })
	if st != errSecSuccess && st != errSecItemNotFound {
		return fmt.Errorf("darwin: keychain delete failed (OSStatus %d)", st)
	}
	return nil
}

var _ = errSecDuplicateItem
