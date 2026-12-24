// Command release-sign is the release owner's tool (internal/release,
// docs/releasing.md): it generates Ed25519 release keys, writes
// SHA256SUMS with a signature that users check by hand (docs/updates.md),
// builds and signs release manifests and HSTS preload lists, and
// verifies signed files. It is a developer tool and is never linked into
// the browser, which has no updater.
//
//	release-sign keygen -out release.key [-encrypt -pass-file F]
//	release-sign pubkey -key release.key [-pem]
//	release-sign hsts -key release.key -in netload/hsts_preload.txt -out hsts-preload.json
//	release-sign manifest -key release.key -version 0.2.0 \
//	    -asset linux/amd64=dist/ombrine-0.2.0-linux-amd64.tar.gz=https://dl.ombrine.org/0.2.0/ombrine-0.2.0-linux-amd64.tar.gz \
//	    -hsts hsts-preload.json=https://dl.ombrine.org/hsts-preload.json -out stable.json
//	release-sign sums -key release.key -out dist/SHA256SUMS dist/*.tar.gz dist/*.zip
//	release-sign verify -pub ed25519:... -in stable.json
//
// Private keys are PKCS#8 PEM files, plain or passphrase-encrypted (PBES2,
// as "openssl pkcs8 -topk8 -v2 aes-256-cbc" writes); -pass-file gives
// the passphrase. -key may be given several times (or as a
// comma-separated list) to sign with an old and a new key while rotating.
//
// Keys held in a hardware token never leave it: write the unsigned
// payload (-payload-out instead of -key), turn it into the bytes to sign
// (pae), sign those with the token (raw Ed25519), and assemble the
// signed file (attach).
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"browser/internal/release"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

const usage = `usage: release-sign <command> [flags]

commands:
  keygen    generate a release key (private key file + public key to publish)
  pubkey    print the public key of a private key file (-pem: PEM for openssl)
  manifest  build and sign a release manifest (or write it unsigned: -payload-out)
  hsts      sign an HSTS preload refresh from the hsts_preload.txt format (or -payload-out)
  sums      write SHA256SUMS for files plus SHA256SUMS.sig (raw Ed25519, checkable with openssl)
  pae       print the bytes to sign for an unsigned payload (hardware-token signing)
  attach    assemble a signed file from a payload and raw signatures
  verify    verify a signed manifest or HSTS file, or a raw signature (-sig)
`

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	cmds := map[string]func([]string, io.Writer, io.Writer) error{
		"keygen": cmdKeygen, "pubkey": cmdPubkey, "manifest": cmdManifest, "hsts": cmdHSTS,
		"sums": cmdSums, "pae": cmdPAE, "attach": cmdAttach, "verify": cmdVerify,
	}
	switch args[0] {
	case "-h", "-help", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	}
	cmd := cmds[args[0]]
	if cmd == nil {
		fmt.Fprint(stderr, usage)
		return 2
	}
	if err := cmd(args[1:], stdout, stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintln(stderr, "release-sign:", err)
		return 1
	}
	return 0
}

// multi is a repeatable string flag.
type multi []string

func (m *multi) String() string { return strings.Join(*m, ",") }
func (m *multi) Set(s string) error {
	*m = append(*m, s)
	return nil
}

// list splits repeated and comma-separated values.
func (m multi) list() []string {
	var out []string
	for _, p := range m {
		for _, q := range strings.Split(p, ",") {
			if q = strings.TrimSpace(q); q != "" {
				out = append(out, q)
			}
		}
	}
	return out
}

func newFlags(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("release-sign "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

// keyFlags are the signing-key flags shared by the commands.
type keyFlags struct {
	keys     multi
	passFile string

	loaded []ed25519.PrivateKey // cached: keys are read and decrypted once
	pass   string               // cached: a -pass-file pipe can be read only once
	passOK bool
}

// passphrase reads -pass-file once per run.
func (k *keyFlags) passphrase() (string, error) {
	if !k.passOK {
		p, err := readPassphrase(k.passFile)
		if err != nil {
			return "", err
		}
		k.pass, k.passOK = p, true
	}
	return k.pass, nil
}

func (k *keyFlags) register(fs *flag.FlagSet) {
	fs.Var(&k.keys, "key", "private key file (PKCS#8 PEM, plain or encrypted); repeatable to sign with several keys while rotating")
	fs.StringVar(&k.passFile, "pass-file", "", "file whose first line is the passphrase of encrypted keys (a pipe works: <(pass show release-key))")
}

func (k *keyFlags) load() ([]ed25519.PrivateKey, error) {
	if k.loaded != nil {
		return k.loaded, nil
	}
	var keys []ed25519.PrivateKey
	for _, p := range k.keys.list() {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		key, err := parseKeyPEM(p, b, k.passphrase)
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	if len(keys) == 0 {
		return nil, errors.New("-key is required")
	}
	k.loaded = keys
	return keys, nil
}

func pubOf(k ed25519.PrivateKey) release.PublicKey {
	pub := k.Public().(ed25519.PublicKey)
	return release.PublicKey{ID: release.KeyID(pub), Key: pub}
}

func cmdKeygen(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("keygen", stderr)
	out := fs.String("out", "", "private key file to create (refuses to overwrite)")
	encrypt := fs.Bool("encrypt", false, "encrypt the key with the passphrase from -pass-file (PBES2: PBKDF2-HMAC-SHA256, 600000 iterations, AES-256-CBC)")
	passFile := fs.String("pass-file", "", "file whose first line is the passphrase (with -encrypt)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *out == "" {
		return errors.New("keygen: -out is required")
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return err
	}
	blk := &pem.Block{Type: "PRIVATE KEY", Bytes: der}
	if *encrypt {
		pass, err := readPassphrase(*passFile)
		if err != nil {
			return err
		}
		enc, err := encryptPKCS8(der, pass, encryptIterations)
		if err != nil {
			return err
		}
		blk = &pem.Block{Type: "ENCRYPTED PRIVATE KEY", Bytes: enc}
	}
	f, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := pem.Encode(f, blk); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "private key: %s (keep it offline; never commit it)\nkey id:      %s\npublic key:  %s\n", *out, release.KeyID(pub), release.FormatPublicKey(pub))
	return nil
}

func cmdPubkey(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("pubkey", stderr)
	var kf keyFlags
	kf.register(fs)
	asPEM := fs.Bool("pem", false, "print PEM (SubjectPublicKeyInfo) public keys, as openssl wants, instead of the ed25519:<base64> form")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ks, err := kf.load()
	if err != nil {
		return err
	}
	var pubs []string
	for _, k := range ks {
		pub := k.Public().(ed25519.PublicKey)
		if *asPEM {
			der, err := x509.MarshalPKIXPublicKey(pub)
			if err != nil {
				return err
			}
			if err := pem.Encode(stdout, &pem.Block{Type: "PUBLIC KEY", Bytes: der}); err != nil {
				return err
			}
			continue
		}
		pubs = append(pubs, release.FormatPublicKey(pub))
	}
	if !*asPEM {
		fmt.Fprintln(stdout, strings.Join(pubs, ","))
	}
	return nil
}

func parseTime(s string) (time.Time, error) {
	if s == "" || s == "now" {
		return time.Now().UTC().Truncate(time.Second), nil
	}
	return time.Parse(time.RFC3339, s)
}

func fileSum(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// writeOut writes a published output (0644, replacing an earlier one);
// "" or "-" is stdout.
func writeOut(path string, b []byte, stdout io.Writer) error {
	if path == "" || path == "-" {
		_, err := stdout.Write(b)
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// signOrWrite signs payload with keys, or with -payload-out writes it
// unsigned for a hardware token (pae, then attach).
func signOrWrite(typ string, payload []byte, kf *keyFlags, payloadOut, out string, stdout io.Writer) error {
	if payloadOut != "" {
		if len(kf.keys) > 0 {
			return errors.New("-payload-out writes the unsigned payload: give no -key")
		}
		return writeOut(payloadOut, payload, stdout)
	}
	ks, err := kf.load()
	if err != nil {
		return err
	}
	env, err := release.Sign(typ, payload, ks...)
	if err != nil {
		return err
	}
	var pubs []release.PublicKey
	for _, k := range ks {
		pubs = append(pubs, pubOf(k))
	}
	if err := openTyped(typ, env, pubs); err != nil {
		return err
	}
	return writeOut(out, env, stdout)
}

// openTyped checks a signed file exactly as a browser will (type, size
// limit, signature, payload), so the tool never writes a file browsers
// refuse.
func openTyped(typ string, env []byte, keys []release.PublicKey) error {
	var err error
	if typ == release.HSTSType {
		_, err = release.OpenHSTSList(env, keys)
	} else {
		_, err = release.OpenManifest(env, keys)
	}
	if err != nil {
		limit := release.MaxManifestSize
		if typ == release.HSTSType {
			limit = release.MaxHSTSFileSize
		}
		return fmt.Errorf("the signed file (%d bytes; browsers accept up to %d) would be refused: %w", len(env), limit, err)
	}
	return nil
}

func cmdManifest(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("manifest", stderr)
	var kf keyFlags
	kf.register(fs)
	var assets multi
	fs.Var(&assets, "asset", "a build: os/arch[/variant]=FILE=URL, or os/arch[/variant]=sha256:HEX:SIZE=URL (repeatable)")
	version := fs.String("version", "", "release version (semantic versioning, e.g. 0.2.0)")
	channel := fs.String("channel", "stable", "release channel")
	minimum := fs.String("min", "", "minimum supported version: older builds are told to update urgently")
	notes := fs.String("notes", "", "https URL of the release notes")
	released := fs.String("released", "now", "release time (RFC 3339); must be later than the previous manifest's")
	expires := fs.Duration("expires", 30*24*time.Hour, "how long the signed manifest stays valid (re-sign before it expires; at most 180 days)")
	hsts := fs.String("hsts", "", "signed HSTS preload file to reference: FILE=URL")
	pub := fs.String("pub", "", "public keys to check the -hsts file with (needed with -payload-out; default: the -key keys)")
	payloadOut := fs.String("payload-out", "", "write the unsigned manifest payload here instead of signing (hardware tokens: then pae and attach)")
	out := fs.String("out", "", "signed manifest to write (default: stdout)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rel, err := parseTime(*released)
	if err != nil {
		return fmt.Errorf("-released: %w", err)
	}
	m := &release.Manifest{Schema: 1, Product: release.Product, Channel: *channel, Version: *version,
		Released: rel, Expires: rel.Add(*expires), MinimumVersion: *minimum, NotesURL: *notes}
	for _, a := range assets {
		asset, err := parseAsset(a)
		if err != nil {
			return fmt.Errorf("-asset %q: %w", a, err)
		}
		m.Assets = append(m.Assets, asset)
	}
	if *hsts != "" {
		file, u, ok := strings.Cut(*hsts, "=")
		if !ok {
			return errors.New("-hsts: want FILE=URL")
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		var pubs []release.PublicKey
		if *pub != "" {
			if pubs, err = release.ParsePublicKeys(*pub); err != nil {
				return err
			}
		} else if *payloadOut == "" {
			ks, err := kf.load()
			if err != nil {
				return err
			}
			for _, k := range ks {
				pubs = append(pubs, pubOf(k))
			}
		}
		if len(pubs) == 0 {
			return errors.New("-hsts with -payload-out: give -pub to check the HSTS file")
		}
		l, err := release.OpenHSTSList(raw, pubs)
		if err != nil {
			return fmt.Errorf("-hsts %s: %w", file, err)
		}
		sum := sha256.Sum256(raw)
		m.HSTSPreload = &release.DataFile{URL: u, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(raw)), Released: l.Released}
	}
	if err := m.Validate(); err != nil {
		return err
	}
	payload, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return signOrWrite(release.ManifestType, payload, &kf, *payloadOut, *out, stdout)
}

// parseAsset parses os/arch[/variant]=FILE=URL or
// os/arch[/variant]=sha256:HEX:SIZE=URL.
func parseAsset(s string) (release.Asset, error) {
	var a release.Asset
	plat, rest, ok := strings.Cut(s, "=")
	if !ok {
		return a, errors.New("want os/arch[/variant]=FILE=URL")
	}
	src, u, ok := strings.Cut(rest, "=")
	if !ok {
		return a, errors.New("want os/arch[/variant]=FILE=URL")
	}
	p := strings.Split(plat, "/")
	if len(p) < 2 || len(p) > 3 {
		return a, errors.New("platform must be os/arch or os/arch/variant")
	}
	a.OS, a.Arch = p[0], p[1]
	if len(p) == 3 {
		a.Variant = p[2]
	}
	a.URL = u
	if h, ok := strings.CutPrefix(src, "sha256:"); ok {
		hexsum, size, ok := strings.Cut(h, ":")
		if !ok {
			return a, errors.New("want sha256:HEX:SIZE")
		}
		n, err := strconv.ParseInt(size, 10, 64) // strict: no "100MB", no octal "0100"
		if err != nil || n <= 0 || (len(size) > 1 && size[0] == '0') {
			return a, fmt.Errorf("invalid size %q: want a decimal byte count", size)
		}
		a.SHA256, a.Size = strings.ToLower(hexsum), n
		return a, nil
	}
	sum, n, err := fileSum(src)
	if err != nil {
		return a, err
	}
	a.SHA256, a.Size = sum, n
	return a, nil
}

func cmdHSTS(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("hsts", stderr)
	var kf keyFlags
	kf.register(fs)
	in := fs.String("in", "", "HSTS list in the hsts_preload.txt format")
	released := fs.String("released", "now", "release time of the list (RFC 3339)")
	payloadOut := fs.String("payload-out", "", "write the unsigned payload here instead of signing (hardware tokens: then pae and attach)")
	out := fs.String("out", "", "signed HSTS file to write (default: stdout)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *in == "" {
		return errors.New("hsts: -in is required")
	}
	txt, err := os.ReadFile(*in)
	if err != nil {
		return err
	}
	rel, err := parseTime(*released)
	if err != nil {
		return fmt.Errorf("-released: %w", err)
	}
	l, err := release.HSTSListFromText(string(txt), rel)
	if err != nil {
		return fmt.Errorf("%s: %w", *in, err)
	}
	payload, err := json.Marshal(l)
	if err != nil {
		return err
	}
	if _, err := release.ParseHSTSList(payload); err != nil {
		return err
	}
	return signOrWrite(release.HSTSType, payload, &kf, *payloadOut, *out, stdout)
}

// cmdSums writes SHA256SUMS (sha256sum format, sorted by file name) and
// SHA256SUMS.sig, a raw 64-byte Ed25519 signature of it that stock
// OpenSSL 3 checks:
//
//	openssl pkeyutl -verify -pubin -inkey release-key.pub.pem -rawin -in SHA256SUMS -sigfile SHA256SUMS.sig
func cmdSums(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("sums", stderr)
	var kf keyFlags
	kf.register(fs)
	out := fs.String("out", "SHA256SUMS", "checksum file to write; the signature goes to OUT.sig")
	if err := fs.Parse(args); err != nil {
		return err
	}
	files := fs.Args()
	if len(files) == 0 {
		return errors.New("sums: name the files to list")
	}
	ks, err := kf.load()
	if err != nil {
		return err
	}
	if len(ks) != 1 {
		return errors.New("sums: a raw signature takes exactly one -key")
	}
	type ent struct{ name, sum string }
	var ents []ent
	seen := map[string]bool{}
	for _, f := range files {
		name := filepath.Base(f)
		if seen[name] {
			return fmt.Errorf("sums: two files named %s", name)
		}
		seen[name] = true
		if strings.ContainsAny(name, "\n\\") {
			return fmt.Errorf("sums: unsupported file name %q", name)
		}
		sum, _, err := fileSum(f)
		if err != nil {
			return err
		}
		ents = append(ents, ent{name, sum})
	}
	sort.Slice(ents, func(i, j int) bool { return ents[i].name < ents[j].name })
	var b strings.Builder
	for _, e := range ents {
		b.WriteString(e.sum + "  " + e.name + "\n")
	}
	data := []byte(b.String())
	if err := os.WriteFile(*out, data, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(*out+".sig", ed25519.Sign(ks[0], data), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "wrote %s (%d files) and %s.sig (key %s)\n", *out, len(ents), *out, release.KeyID(ks[0].Public().(ed25519.PublicKey)))
	return nil
}

// payloadType maps -type to the DSSE payload type.
func payloadType(s string) (string, error) {
	switch s {
	case "manifest":
		return release.ManifestType, nil
	case "hsts":
		return release.HSTSType, nil
	}
	return "", errors.New("-type must be manifest or hsts")
}

// checkPayload validates an unsigned payload before it is signed.
func checkPayload(typ string, payload []byte) error {
	if typ == release.ManifestType {
		_, err := release.ParseManifest(payload)
		return err
	}
	_, err := release.ParseHSTSList(payload)
	return err
}

// cmdPAE writes the bytes a hardware token must sign (DSSE's
// pre-authentication encoding of the payload and its type).
func cmdPAE(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("pae", stderr)
	typ := fs.String("type", "manifest", "payload type: manifest or hsts")
	in := fs.String("in", "", "unsigned payload (from -payload-out)")
	out := fs.String("out", "", "file for the bytes to sign (default: stdout)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	pt, err := payloadType(*typ)
	if err != nil {
		return err
	}
	payload, err := os.ReadFile(*in)
	if err != nil {
		return err
	}
	if err := checkPayload(pt, payload); err != nil {
		return err
	}
	return writeOut(*out, release.PAE(pt, payload), stdout)
}

// readSig reads a raw 64-byte signature file, or its base64 text.
func readSig(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) == ed25519.SignatureSize {
		return b, nil
	}
	if s, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b))); err == nil && len(s) == ed25519.SignatureSize {
		return s, nil
	}
	return nil, fmt.Errorf("%s: not a 64-byte Ed25519 signature (raw or base64)", path)
}

// cmdAttach assembles a signed file from a payload and signatures made
// elsewhere (a hardware token); every signature must verify with one of
// -pub before anything is written.
func cmdAttach(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("attach", stderr)
	typ := fs.String("type", "manifest", "payload type: manifest or hsts")
	in := fs.String("in", "", "unsigned payload (from -payload-out)")
	var sigs multi
	fs.Var(&sigs, "sig", "raw Ed25519 signature of the pae bytes (repeatable)")
	pub := fs.String("pub", "", "public keys of the signers (ed25519:..., comma-separated)")
	out := fs.String("out", "", "signed file to write (default: stdout)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	pt, err := payloadType(*typ)
	if err != nil {
		return err
	}
	payload, err := os.ReadFile(*in)
	if err != nil {
		return err
	}
	if err := checkPayload(pt, payload); err != nil {
		return err
	}
	keys, err := release.ParsePublicKeys(*pub)
	if err != nil {
		return err
	}
	if len(keys) == 0 || len(sigs.list()) == 0 {
		return errors.New("attach: -sig and -pub are required")
	}
	pae := release.PAE(pt, payload)
	env := release.Envelope{PayloadType: pt, Payload: base64.StdEncoding.EncodeToString(payload)}
	for _, p := range sigs.list() {
		sig, err := readSig(p)
		if err != nil {
			return err
		}
		id := ""
		for _, k := range keys {
			if ed25519.Verify(k.Key, pae, sig) {
				id = k.ID
				break
			}
		}
		if id == "" {
			return fmt.Errorf("%s: the signature does not verify with any -pub key", p)
		}
		env.Signatures = append(env.Signatures, release.Signature{KeyID: id, Sig: base64.StdEncoding.EncodeToString(sig)})
	}
	b, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := openTyped(pt, b, keys); err != nil {
		return err
	}
	return writeOut(*out, b, stdout)
}

func cmdVerify(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("verify", stderr)
	pub := fs.String("pub", "", "trusted public keys (ed25519:..., comma-separated), as keygen and pubkey print them")
	in := fs.String("in", "", "signed manifest or HSTS file, or the file signed by -sig")
	sigFile := fs.String("sig", "", "raw Ed25519 signature of -in (e.g. SHA256SUMS.sig)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	keys, err := release.ParsePublicKeys(*pub)
	if err != nil {
		return err
	}
	if len(keys) == 0 || *in == "" {
		return errors.New("verify: -pub and -in are required")
	}
	raw, err := os.ReadFile(*in)
	if err != nil {
		return err
	}
	if *sigFile != "" {
		sig, err := readSig(*sigFile)
		if err != nil {
			return err
		}
		for _, k := range keys {
			if ed25519.Verify(k.Key, raw, sig) {
				fmt.Fprintf(stdout, "OK: %s signed by key %s\n", filepath.Base(*in), k.ID)
				return nil
			}
		}
		return errors.New("verify: the signature does not match any -pub key")
	}
	// dispatch on the declared type: each kind has its own size limit
	// (an HSTS list is far larger than any manifest)
	var head struct {
		PayloadType string `json:"payloadType"`
	}
	if len(raw) <= release.MaxHSTSFileSize && json.Unmarshal(raw, &head) == nil &&
		(head.PayloadType == release.HSTSType || head.PayloadType == release.LegacyHSTSType) {
		l, err := release.OpenHSTSList(raw, keys)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "OK: HSTS preload list released %s, %d hosts\n", l.Released.Format(time.RFC3339), len(l.Entries))
		return nil
	}
	if m, err := release.OpenManifest(raw, keys); err == nil {
		fmt.Fprintf(stdout, "OK: manifest %s %s, released %s, expires %s, %d builds\n", m.Channel, m.Version,
			m.Released.Format(time.RFC3339), m.Expires.Format(time.RFC3339), len(m.Assets))
		if time.Now().After(m.Expires) {
			fmt.Fprintln(stdout, "WARNING: the manifest has expired; browsers refuse it. Re-sign it.")
		}
		return nil
	} else if !errors.Is(err, release.ErrWrongType) {
		return err
	}
	l, err := release.OpenHSTSList(raw, keys)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "OK: HSTS preload list released %s, %d hosts\n", l.Released.Format(time.RFC3339), len(l.Entries))
	return nil
}
