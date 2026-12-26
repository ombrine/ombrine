#!/bin/sh
# ios/build.sh: build the Ombrine iOS unsigned .ipa (arm64) and simulator .app.
#
#   ios/build.sh                    # build device unsigned .ipa + simulator .app
#   TARGETS=sim ios/build.sh        # simulator .app only
#   TARGETS=device ios/build.sh     # device unsigned .ipa only
#   STUB=1 ios/build.sh             # link against ios/stub/ombrine_stub.c (no Go ios.go)
#
# Steps:
#   1. Compile libombrine.a + libombrine.h via `go build -buildmode=c-archive`
#      (CGO_ENABLED=1, Xcode clang wrapper) for ios/arm64 and the host simulator
#      arch, or compile the C stub when STUB=1.
#   2. Build Ombrine.app with xcodebuild (CODE_SIGNING_ALLOWED=NO, no signing
#      identities or secrets).
#   3. Package Payload/Ombrine.app into an unsigned Ombrine-unsigned.ipa and
#      print SHA-256 digests.
#
# Environment:
#   TARGETS             space-separated: "device sim" (default), "device", or "sim"
#   STUB                1 to build against ios/stub/ombrine_stub.c (default: 0)
#   MIN_IOS             minimum iOS deployment target (default: 15.0)
#   SIM_ARCH            simulator arch: x86_64 or arm64 (default: host uname -m)
#   CONFIGURATION       Xcode build configuration: Release (default) or Debug
#   OUT                 output directory (default: ios/out in the repo; git-ignored)
#   VERSION_NAME        CFBundleShortVersionString (default: 0.0.0)
#   VERSION_CODE        CFBundleVersion (default: 1)
#   GO                  go command (default: go)
#   SOURCE_DATE_EPOCH   timestamp for deterministic .ipa zip entries (default: 0)
set -eu

repo=$(cd "$(dirname "$0")/.." && pwd)
TARGETS=${TARGETS:-device sim}
STUB=${STUB:-0}
MIN_IOS=${MIN_IOS:-15.0}
SIM_ARCH=${SIM_ARCH:-$(uname -m)}
CONFIGURATION=${CONFIGURATION:-Release}
OUT=${OUT:-$repo/ios/out}
VERSION_NAME=${VERSION_NAME:-0.0.0}
VERSION_CODE=${VERSION_CODE:-1}
GO=${GO:-go}

if [ -z "${SOURCE_DATE_EPOCH:-}" ]; then
  SOURCE_DATE_EPOCH=$(git -C "$repo" log -1 --format=%ct 2>/dev/null || echo 0)
fi
export SOURCE_DATE_EPOCH

command -v xcodebuild >/dev/null || { echo "build.sh: xcodebuild (Xcode on macOS) is required" >&2; exit 1; }
command -v xcrun >/dev/null || { echo "build.sh: xcrun is required" >&2; exit 1; }
command -v python3 >/dev/null || { echo "build.sh: python3 is required" >&2; exit 1; }

if [ "$STUB" = "0" ] && [ ! -f "$repo/cmd/browser/ios.go" ]; then
  echo "build.sh: cmd/browser/ios.go not found; pass STUB=1 to build against ios/stub/ombrine_stub.c" >&2
  exit 1
fi

mkdir -p "$OUT/wrappers" "$OUT/lib/iphoneos" "$OUT/lib/iphonesimulator" \
         "$OUT/build/iphoneos" "$OUT/build/iphonesimulator" "$OUT/derived"

make_cc_wrapper() {
  wrapper="$1"
  sdk="$2"
  arch="$3"
  target_triple="$4"
  clang_bin=$(xcrun --sdk "$sdk" --find clang)
  sdk_path=$(xcrun --sdk "$sdk" --show-sdk-path)
  cat >"$wrapper" <<EOF
#!/bin/sh
exec "$clang_bin" -arch $arch -isysroot "$sdk_path" -target $target_triple "\$@"
EOF
  chmod +x "$wrapper"
}

build_lib() {
  sdk="$1"
  arch="$2"
  goarch="$3"
  triple="$4"
  libdir="$OUT/lib/$sdk"
  cc="$OUT/wrappers/cc-$sdk-$arch.sh"
  make_cc_wrapper "$cc" "$sdk" "$arch" "$triple"

  if [ "$STUB" = "1" ]; then
    echo "clang stub ($sdk/$arch) -> $libdir/libombrine.a"
    "$cc" -O2 -Wall -Wextra -c "$repo/ios/stub/ombrine_stub.c" -o "$libdir/ombrine_stub.o"
    ar_bin=$(xcrun --sdk "$sdk" --find ar)
    "$ar_bin" rcs "$libdir/libombrine.a" "$libdir/ombrine_stub.o"
    cp "$repo/ios/stub/libombrine.h" "$libdir/libombrine.h"
  else
    echo "go build c-archive (ios/$goarch, $sdk) -> $libdir/libombrine.a"
    (cd "$repo" && \
      CGO_ENABLED=1 GOOS=ios GOARCH="$goarch" CC="$cc" \
      "$GO" build -buildmode=c-archive -trimpath -buildvcs=false \
      -ldflags="-s -w -buildid=" \
      -o "$libdir/libombrine.a" ./cmd/browser)
  fi
}

build_app() {
  sdk="$1"
  arch="$2"
  libdir="$OUT/lib/$sdk"
  builddir="$OUT/build/$sdk"
  echo "xcodebuild ($sdk/$arch, $CONFIGURATION, unsigned)"
  xcodebuild \
    -project "$repo/ios/Ombrine.xcodeproj" \
    -target Ombrine \
    -configuration "$CONFIGURATION" \
    -sdk "$sdk" \
    OBJROOT="$OUT/derived/obj" \
    SYMROOT="$OUT/derived/sym" \
    ARCHS="$arch" \
    ONLY_ACTIVE_ARCH=YES \
    IPHONEOS_DEPLOYMENT_TARGET="$MIN_IOS" \
    MARKETING_VERSION="$VERSION_NAME" \
    CURRENT_PROJECT_VERSION="$VERSION_CODE" \
    OMBRINE_LIB_DIR="$libdir" \
    CONFIGURATION_BUILD_DIR="$builddir" \
    CODE_SIGNING_ALLOWED=NO \
    CODE_SIGNING_REQUIRED=NO \
    CODE_SIGN_IDENTITY="" \
    DEVELOPMENT_TEAM="" \
    build
}

package_ipa() {
  app_dir="$1"
  ipa_out="$2"
  echo "packaging unsigned .ipa -> $ipa_out"
  python3 - "$app_dir" "$ipa_out" "$SOURCE_DATE_EPOCH" <<'PY'
import os, stat, sys, time, zipfile

app_dir, ipa_out, epoch_s = sys.argv[1], sys.argv[2], sys.argv[3]
epoch = int(epoch_s) if epoch_s.isdigit() else 0
# ZIP timestamps start at 1980-01-01.
dt = time.gmtime(max(epoch, 315532800))[:6]
app_name = os.path.basename(app_dir.rstrip("/"))

entries = []
for root, dirs, files in os.walk(app_dir):
    dirs.sort()
    files.sort()
    rel_root = os.path.relpath(root, app_dir)
    for name in files:
        full = os.path.join(root, name)
        rel = name if rel_root == "." else os.path.join(rel_root, name)
        arc = os.path.join("Payload", app_name, rel).replace(os.sep, "/")
        entries.append((arc, full))
entries.sort(key=lambda item: item[0])

with zipfile.ZipFile(ipa_out, "w", compression=zipfile.ZIP_DEFLATED, compresslevel=9) as zf:
    for arc, full in entries:
        st = os.lstat(full)
        zi = zipfile.ZipInfo(arc, date_time=dt)
        zi.create_system = 3 # Unix
        zi.external_attr = (st.st_mode & 0xFFFF) << 16
        if stat.S_ISLNK(st.st_mode):
            zi.compress_type = zipfile.ZIP_STORED
            zf.writestr(zi, os.readlink(full).encode("utf-8"))
        else:
            zi.compress_type = zipfile.ZIP_DEFLATED
            with open(full, "rb") as f:
                zf.writestr(zi, f.read())
PY
}

for t in $TARGETS; do
  case "$t" in
    device)
      build_lib iphoneos arm64 arm64 "arm64-apple-ios${MIN_IOS}"
      build_app iphoneos arm64
      package_ipa "$OUT/build/iphoneos/Ombrine.app" "$OUT/Ombrine-unsigned.ipa"
      echo "device unsigned .ipa sha256: $(shasum -a 256 "$OUT/Ombrine-unsigned.ipa" | awk '{print $1}')"
      ls -lh "$OUT/Ombrine-unsigned.ipa"
      ;;
    sim)
      case "$SIM_ARCH" in
        x86_64) sim_goarch=amd64 ;;
        arm64)  sim_goarch=arm64 ;;
        *) echo "build.sh: unsupported SIM_ARCH=$SIM_ARCH" >&2; exit 1 ;;
      esac
      build_lib iphonesimulator "$SIM_ARCH" "$sim_goarch" "${SIM_ARCH}-apple-ios${MIN_IOS}-simulator"
      build_app iphonesimulator "$SIM_ARCH"
      echo "simulator .app binary sha256: $(shasum -a 256 "$OUT/build/iphonesimulator/Ombrine.app/Ombrine" | awk '{print $1}')"
      ls -lh "$OUT/build/iphonesimulator/Ombrine.app/Ombrine"
      ;;
    *)
      echo "build.sh: unknown target '$t' (use 'device' and/or 'sim')" >&2
      exit 1
      ;;
  esac
done
