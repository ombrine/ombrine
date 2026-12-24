package netload

import (
	"crypto/x509"
	"io"
	"os"
	"path/filepath"
	"sync"

	"browser/internal/androidenv"
)

// Android trust store. A GOOS=linux binary (the x86_64 Android build)
// finds no system roots on Android, and a GOOS=android one reads only
// /system/etc/security/cacerts, which Android 14+ no longer uses: the
// roots live in the updatable Conscrypt APEX (and roots Google removed
// there may still sit in the frozen /system copy). Under the Android
// shell, netload's own TLS (page loads, WebSocket, the DoT resolver of
// androiddns.go) verifies against androidRootPool: the APEX directory
// when it holds certificates, else the /system one, never both. Other
// clients with nil RootCAs use crypto/x509's system pool: init points
// SSL_CERT_DIR at the same directory unless the shell set SSL_CERT_DIR
// or SSL_CERT_FILE itself. User-installed CAs are not trusted (Android's
// default for apps targeting API 24+); the user's "disable" switches on
// system CAs live in /data/misc/user, which apps cannot read, and are
// not honoured.

// androidCertDirs are Android's root CA directories, preferred first.
var androidCertDirs = []string{
	"/apex/com.android.conscrypt/cacerts", // Android 14+
	"/system/etc/security/cacerts",
}

// Bounds on reading a CA directory (Android ships about 150 roots of
// 2-8 KB each: PEM plus a text dump).
const (
	maxCAFiles     = 1024
	maxCAFileBytes = 64 << 10
	maxCATotal     = 16 << 20
)

func init() {
	if !androidenv.Active() || os.Getenv("SSL_CERT_DIR") != "" || os.Getenv("SSL_CERT_FILE") != "" {
		return
	}
	for _, d := range androidCertDirs {
		if dirHasEntries(d) {
			os.Setenv("SSL_CERT_DIR", d) // read lazily by crypto/x509 on first use
			return
		}
	}
}

func dirHasEntries(d string) bool {
	f, err := os.Open(d)
	if err != nil {
		return false
	}
	defer f.Close()
	names, _ := f.Readdirnames(1)
	return len(names) > 0
}

var androidRoots struct {
	once sync.Once
	pool *x509.CertPool // nil: none found
	ta   *trustAnchors
}

// androidRootPool returns the Android root pool (shared: never modify
// it), nil when not under the Android shell or when no root was found.
func androidRootPool() *x509.CertPool {
	if !androidenv.Active() {
		return nil
	}
	androidRoots.once.Do(func() {
		for _, d := range androidCertDirs {
			if p, n := loadCADir(d); n > 0 {
				androidRoots.pool = p
				androidRoots.ta = &trustAnchors{pool: p, added: map[[32]byte]bool{}}
				return
			}
		}
	})
	return androidRoots.pool
}

// androidAnchors is the trust anchors without added roots under the
// Android shell (nil elsewhere: crypto/x509's system roots apply).
func androidAnchors() *trustAnchors {
	if androidRootPool() == nil {
		return nil
	}
	return androidRoots.ta
}

// loadCADir reads the PEM certificates of directory d (Android's
// <hash>.<n> files), within the bounds above, and returns the pool and
// the number of certificates added.
func loadCADir(d string) (*x509.CertPool, int) {
	f, err := os.Open(d)
	if err != nil {
		return nil, 0
	}
	ents, _ := f.ReadDir(maxCAFiles)
	f.Close()
	pool := x509.NewCertPool()
	n, total := 0, 0
	for _, e := range ents {
		if !e.Type().IsRegular() && e.Type()&os.ModeSymlink == 0 {
			continue
		}
		b, err := readCAFile(filepath.Join(d, e.Name()))
		if err != nil || len(b) == 0 {
			continue
		}
		if total += len(b); total > maxCATotal {
			break
		}
		if pool.AppendCertsFromPEM(b) {
			n++
		}
	}
	return pool, n
}

func readCAFile(p string) ([]byte, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|oNonblock, 0) // (a FIFO must not block)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() || st.Size() > maxCAFileBytes {
		return nil, os.ErrInvalid
	}
	return io.ReadAll(io.LimitReader(f, maxCAFileBytes))
}
