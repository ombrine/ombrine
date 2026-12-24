# Contributing to Ombrine

Thank you for helping. Ombrine is a web browser written in pure Go. This
page lists the rules every change must follow and explains why they
exist. Read [ARCHITECTURE.md](ARCHITECTURE.md) before you start: it maps
the packages and defines the contracts between them.

- Building: [docs/building.md](docs/building.md)
- Testing: [docs/testing.md](docs/testing.md)
- How the code fits together: [docs/internals.md](docs/internals.md)
- User manual: [docs/README.md](docs/README.md)

## Get the code and report bugs

```sh
git clone https://github.com/ombrine/ombrine.git
```

File bugs and feature requests at
https://github.com/ombrine/ombrine/issues. A good bug report gives the
Ombrine version (from about:version), your system, the page or a small
HTML file that shows the problem, and what Chromium or Firefox does
instead.

## Report security issues privately

Never report a vulnerability in a public issue or pull request. Follow
[.github/SECURITY.md](.github/SECURITY.md) instead. The security model is
described in [docs/security-model.md](docs/security-model.md), and the
known gaps are tracked in [docs/security-status.md](docs/security-status.md).

## Pure Go, and no C

Every byte of untrusted input (HTML, CSS, JavaScript, images, fonts,
media, network data) is parsed by memory-safe Go code. That is the
point of the project, so these rules have no exceptions beyond the ones
listed:

- **No cgo.** Builds use `CGO_ENABLED=0`. Never write `import "C"`.
- **No C libraries,** and no bindings to them.
- **No `os/exec` in the browser.** The browser never launches other
  programs. Only developer tools that are never linked into the browser
  may do so: the test oracles (`internal/oracle`, `internal/printoracle`,
  `internal/perfbench`, `internal/rtctest`) and tests.
- **No `unsafe` for parsing.** Platform code may need `unsafe` to talk to
  the OS, but parsers of untrusted data never use it.

### Dependencies

You may use:

- the Go standard library;
- `golang.org/x/image`, `golang.org/x/text` and `golang.org/x/net` (all
  pure Go).

Anything else needs the maintainer's approval first. There are only two
exceptions today:

- `github.com/ebitengine/purego` calls system libraries without cgo. It
  is allowed only in `platform/darwin` (macOS frameworks) and in
  `platform/vaapi` (hardware video through the system's libva on Linux).
  Nothing else may import it.
- Parts of [wazero](https://github.com/tetratelabs/wazero) (Apache-2.0:
  the WebAssembly binary decoder, the validator and converted spec tests)
  are copied into `wasm/internal/wazero/`, with their LICENSE and NOTICE.
  They are our code now: wazero is not a `go.mod` dependency, and only
  `wasm/...` may import that directory.

## No JIT compiler

JavaScript and WebAssembly run in interpreters, and that is deliberate.
A JIT compiler turns code from the web into machine code at run time.
JIT bugs are one of the most common ways attackers break out of a
browser, and a JIT needs memory that is both writable and executable,
which defeats protections the rest of the browser relies on.

Ombrine will not take a JIT unless it comes with a complete, verified
proof of its security: machine-checked, covering the compiler's output
and not only its design. As far as we know, no web browser's JIT has
that today. Until one does, please don't open a pull request that adds a
JIT, a baseline compiler or any other generation of native code at run
time: it won't be merged.

Speed work on the interpreters is very welcome: faster dispatch, inline
caches, better object layouts, less allocation, profile-guided
optimization. Measure it, and keep the rules in this file.

## Untrusted input must never panic or hang

A web page, an image or a network peer must never be able to crash the
browser, freeze it, or make it eat all the memory. In practice:

- Parsers return errors; they don't panic. Where a panic is still
  possible, recover from it at the package boundary.
- Bound recursion depth. Deeply nested input is the classic way to blow
  the stack.
- Cap allocations whose size comes from the input, and check the cap
  *before* you allocate.
- Bound loops. Anything that can run for a long time takes a budget (a
  step count, a byte count, a deadline) or can be interrupted.
- Watch for quadratic behaviour. A linear algorithm on a 10 MB input
  beats a clever one that goes quadratic on a crafted page.

Every parser of untrusted data has a fuzz target. Wrap the body of the
target in `internal/fuzzcheck`, so that the fuzzer also catches inputs
that are slow or allocate too much, not just panics.
[docs/testing.md](docs/testing.md#fuzzing) explains how to write and run
them.

New or changed code should also follow the security guidelines in
[docs/security-guidelines.md](docs/security-guidelines.md) (rule IDs such
as BASE-01). Apply them with judgement: they are guidance, not a
checklist.

## Packages, owners and TODO.md files

The [package map in ARCHITECTURE.md](ARCHITECTURE.md#package-map) gives
every package a purpose and an owner area. The contracts section lists
the public APIs that other packages rely on.

- Keep a change inside the packages it is about. If you need something
  from another package that does not exist yet, write a small local
  adapter or interface, and describe the need in that package's
  `TODO.md`. Don't change another area's internals as a side effect.
- You may add to a contract. Don't rename or remove part of one without
  updating every caller in the same change.
- Each package keeps its open items, known limits and cross-package
  requests in its own `TODO.md`. When you finish an item, update the
  file; when you find a limit you can't fix now, write it down there.

## Tests

- **Every fix comes with a test** that fails before the fix and passes
  after it. For a crash found by fuzzing, add the input to the target's
  seed corpus (`testdata/fuzz/FuzzName/`), so the regression is checked
  by every `go test` run.
- **Every new feature comes with tests.** Each package ships unit tests
  that run with `go test ./<pkg>/...`. Keep them fast: under 30 seconds a
  package.
- Rendering changes should not regress the Chromium oracle (`go run
  ./cmd/oracle`); add a case under `testdata/oracle/` for a layout or
  paint bug you fix.

Before you send a change, run:

```sh
gofmt -l .                          # must print nothing
go build ./... && go vet ./...
go test ./<the packages you changed>/...
```

and, if you changed platform code, cross-build for the other systems:

```sh
GOOS=windows go build ./...
GOOS=darwin go build ./...
```

If you changed go.mod, or bumped the Go version, also run
[govulncheck](https://go.dev/doc/security/vuln/). It is a separate tool:
install it outside the tree, never as a module dependency, with
`GOBIN=$HOME/go-tools/bin go install golang.org/x/vuln/cmd/govulncheck@latest`,
then run `govulncheck ./...`. A called
vulnerability must be fixed by updating the toolchain or the module.

The full suite is `go test ./...`. It takes a while; the oracles, WPT,
fuzzing and the race detector are covered in
[docs/testing.md](docs/testing.md).

## Code style

- Format with `gofmt`. `go vet ./...` must pass.
- Follow the usual Go conventions: short package names, doc comments on
  exported names, errors returned rather than logged.
- Comments explain *why*. Cite the specification section or the
  Chromium behaviour you match when it isn't obvious.
- Platform-specific code goes in files with build constraints
  (`_linux.go`, `//go:build windows`). Make sure the other platforms still
  build.

## Code from other projects

Porting code is fine when its licence is compatible with Apache-2.0
(BSD, MIT, Apache-2.0, and similar). When you port or copy code:

- Keep the original copyright lines at the top of the file, and say what
  it is ported from, for example:

  ```go
  // Copyright (c) 2011-2015 Xiph.Org Foundation
  // Written by Jean-Marc Valin
  //
  // Ported from libopus src/analysis.c (float build); BSD-3-Clause, see doc.go.
  ```

- Add the project, its licence and its copyright holders to
  [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md), then run
  `go generate ./engine` to refresh the copy shown on about:credits.
- Add the path to `knownThirdParty` in `engine/credits_test.go`. That
  test fails when a Go file outside the known list gains a "Ported
  from", "a port of" or "Copyright" header, so a port can't slip in
  without its notice.

Test data and tools that are not linked into the browser are listed in
the last section of THIRD_PARTY_NOTICES.md. Large external test suites
(WPT, test262, the WebGL conformance tests) are never copied into the
repository.

## Translations

Ombrine's interface is translated into French and Spanish. The catalogs
are JSON files in `internal/i18n/locales/<lang>/`, one entry per line,
with the English source next to each translation, so you can review or
fix a translation without reading Go. Follow the terms and style in
`internal/i18n/locales/GLOSSARY.md` (French uses "vous", Spanish uses
"tú", as Chrome does), keep every `{placeholder}` and plural branch, and
run `go test ./internal/i18n`. Start Ombrine with `-ui-lang fr` (or `es`,
or `qps` for the pseudo-locale) to see your changes. A new string in the
code needs its French and Spanish entries in the same change; see
[Translations](ARCHITECTURE.md#translations-internali18n).

## Commit messages

```text
css: linear-time parsing of nested group rules

A page with 20,000 nested @media rules took 32 s to parse, because each
rule re-scanned its parent's block. Parse the block once and hand the
children their ranges.

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
```

- **Subject:** at most 72 characters, imperative mood, no full stop.
  Start with the package or area when there is one (`css:`, `netload:`).
- **Body:** after a blank line, wrapped at 72 columns. Say what changed
  and why. Mention measurements (before and after) for performance work
  and the finding ID for security fixes.
- **AI-assisted work:** if an AI assistant wrote part of the change, add
  a `Co-Authored-By:` trailer naming it, as in the example.

## Licence

Ombrine is licensed under the Apache License, Version 2.0
([LICENSE](LICENSE)). By contributing, you agree that your contribution
is licensed under the same terms.
