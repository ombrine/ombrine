# browser-go

Pure-Go web browser. Read ARCHITECTURE.md first: it defines package ownership and cross-package contracts.

- Security: docs/security-guidelines.md holds the general browser security guidelines (IDs like BASE-01). Use them as guidance for new or changed code, pragmatically rather than as a strict checklist; don't change their requirements. Our gap list against them is docs/security-status.md; engine/SECURITY.md records engine policy; docs/security-model.md is the threat model.
- Docs: the root holds only README, LICENSE, CHANGELOG, CONTRIBUTING, ARCHITECTURE, THIRD_PARTY_NOTICES and this file; everything else goes in docs/ (user manual, building, testing, releasing, privacy, security).

- Build/test: `go build ./... && go vet ./... && go test ./...` (CGO_ENABLED=0 is set globally).
- No cgo, no C libraries, no os/exec, no deps beyond stdlib + golang.org/x/{image,text,net}. Sole exception: github.com/ebitengine/purego, only inside platform/darwin (macOS system frameworks) and platform/vaapi (Linux VA-API via the system libva, for hardware video decode/encode; user decision 2026-12-23), and platform/gpu on Linux (only libEGL.so.1 and libGLESv2.so.2, loaded only inside the sandboxed GPU helper process, for GPU WebGL; user decision 2026-12-24). Helpers: the browser may start its own executable with os.StartProcess (never os/exec, never another program) only for sandboxed helper roles: the GPU helper (GPU WebGL) and the media helper (hardware/OS video codecs: VA-API, VideoToolbox, Media Foundation, V4L2) (user decisions 2026-12-24); GPU drivers and OS codecs load only in those helpers, never in the browser process (done on Linux, macOS and Windows; BROWSER_MEDIA_HELPER=0 is an unsafe developer switch, never an automatic fallback); on Android, platform codecs (MediaCodec) run on the Java side of the app, not in Go (in progress). Vendored code: parts of wazero (Apache-2.0: binary decoder, validator, spec tests) lives in wasm/internal/wazero/ with its LICENSE/NOTICE kept (all Wasm code under wasm/) (user decision 2026-12-23); not a go.mod dependency.
- License: Apache-2.0 (LICENSE).
- Commits: author and committer `cde <cde@>`. Message: subject of at most 72 chars, blank line, body wrapped at 72 (never over 80 chars per line), then a blank line and `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>` (name the model that did the work).
- Code ported or adapted by an AI model: keep every upstream copyright line, and credit the model rather than adding a copyright line for us, e.g. `// Go port co-authored by Claude Opus 5.5 (Anthropic) for Ombrine`.
- Untrusted input must never panic or hang the process; bound recursion, allocations and loops.
- Only edit the package(s) you own; record cross-package needs in that package's TODO.md.
- Scratch files go in /tmp/claude-1000/s/968943146601/scratchpad, not the repo.
- Do NOT run `rm` (each one needs manual approval by the user). Don't delete files at all: overwrite in place, and leave temp files in the scratchpad. Don't work around this with find -delete/unlink/mv either.
