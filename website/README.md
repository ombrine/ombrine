# The ombrine.org website

The project's website is a small static site: plain HTML and one style
sheet, with no JavaScript, no cookies, no analytics and no requests to
other sites. `cmd/mksite` builds it from this directory and from the
user manual in `docs/`.

## Build it

```sh
go run ./cmd/mksite -o _site
```

This writes the site to `_site/` (gitignored), then checks it and exits
with status 1 if a check fails. Existing files in the output directory
are overwritten, and files that are no longer generated are left alone,
so use a fresh directory when you remove a page. To look at it, open
`_site/index.html` or serve the directory with any static file server.

`go test ./cmd/mksite` builds the real site and runs the checks, plus
unit and fuzz tests for the Markdown renderer
(`go test -fuzz=FuzzMarkdown ./cmd/mksite`).

## What comes from where

| Output | Source |
|---|---|
| `index.html`, `features.html`, `download.html`, `privacy.html`, `licence.html`, `404.html` | `website/pages/*.html` (Go `html/template`) |
| `docs/*.html` | `docs/README.md` and the user chapters listed in `manual` in `cmd/mksite/site.go` |
| `changelog.html` | `CHANGELOG.md` |
| `security.html` | `.github/SECURITY.md`, with the intro in `website/pages/security.html` |
| the third-party list on `licence.html` | the "Summary" section of `THIRD_PARTY_NOTICES.md` |
| `docs/images/*.png` | copied from `docs/images/`, only the images a page uses |
| `style.css`, logos, favicons, `CNAME` | `website/static/` (logos and icons copied from `internal/brand/assets`) |

Every page uses `website/templates/base.html`. The manual pages use
`website/templates/doc.html`.

Developer and internal documents (building, testing, internals,
architecture, the security model and status, releasing) aren't rendered:
links to them go to the files on GitHub. `docs/js-native-surface-review.md`
is left out. Links in the manual to sites other than
`github.com/ombrine` are written as their text followed by the address,
without a link (see `allowedExternal`).

To add a chapter to the manual, add its name to `manual` in
`cmd/mksite/site.go`.

## Settings

- **GitHub branch.** Links to files in the repository (developer docs,
  "View the source" links) point to the branch in `repoBranch` in
  `cmd/mksite/site.go` (default `main`). Change it there, or pass
  `-branch NAME` for one build. Templates use `{{.Blob}}` for the
  prefix, never a hard-coded branch.
- **Android certificate.** `download.html` shows the SHA-256 fingerprint
  of the APK signing certificate from
  `website/release/android-cert-sha256.txt` (one line, as
  `apksigner verify --print-certs` prints it). Without that file, the page
  says the fingerprint isn't published yet.

## Rules

- No JavaScript, no inline styles and no event handlers. Every page
  carries the Content Security Policy
  `default-src 'none'; style-src 'self'; img-src 'self'; base-uri 'none'; form-action 'none'`.
- No external requests: system fonts only, every image and style from
  the site itself. Links go only to the site and to `github.com/ombrine`.
- At most 60 KB of HTML and CSS per page, images excluded.
- Every claim must come from `README.md`, `docs/`, `CHANGELOG.md` or the
  code.
- Accessibility: landmarks, a skip link, alt text, visible focus, and
  colour contrast of at least 4.5:1 in both themes (`TestContrast`).

The checker (`checkSite` in `cmd/mksite/check.go`) enforces the
structural rules: links, images and fragments resolve, no forbidden tags,
handlers or inline styles, the policy is present, and pages stay within
the size budget.

## Deployment

`.github/workflows/pages.yml` tests the generator, builds the site and
deploys it to GitHub Pages on every push to `main` that touches the site
or the docs. It uses only the official `actions/*` actions. The custom
domain is set by `website/static/CNAME` (`ombrine.org`) and in the
repository's Pages settings.
