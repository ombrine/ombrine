# browser-go

Pure-Go web browser. Read ARCHITECTURE.md first: it defines package ownership and cross-package contracts.

- Security: SECURITY.md holds the external validator's guidelines (IDs like BASE-01). Use them as guidance for new or changed code, pragmatically rather than as a strict checklist; don't edit that file. Our gap list against it is SECURITY_STATUS.md; engine/SECURITY.md records engine policy.

- Build/test: `go build ./... && go vet ./... && go test ./...` (CGO_ENABLED=0 is set globally).
- No cgo, no C libraries, no os/exec, no deps beyond stdlib + golang.org/x/{image,text,net}. Sole exception: github.com/ebitengine/purego, only inside platform/darwin (macOS system frameworks) and platform/vaapi (Linux VA-API via the system libva, for hardware video decode/encode; user decision 2026-12-23).
- Untrusted input must never panic or hang the process; bound recursion, allocations and loops.
- Only edit the package(s) you own; record cross-package needs in that package's TODO.md.
- Scratch files go in /tmp/claude-1000/s/968943146601/scratchpad, not the repo.
- Do NOT run `rm` (each one needs manual approval by the user). Don't delete files at all: overwrite in place, and leave temp files in the scratchpad. Don't work around this with find -delete/unlink/mv either.
