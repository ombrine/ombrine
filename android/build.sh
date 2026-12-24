#!/bin/sh
# android/build.sh: build the Ombrine Android APK without Gradle.
#
#   ANDROID_SDK=/path/to/sdk android/build.sh            # debug-signed APK
#   ANDROID_SDK=... KEYSTORE=release.p12 KS_ALIAS=ombrine \
#     KS_PASS=env:OMBRINE_KS_PASS android/build.sh        # release signing
#
# Steps: the Go browser for each ABI (arm64-v8a: GOOS=android PIE;
# x86_64: a static GOOS=linux binary, since android/amd64 needs cgo),
# shipped as lib/<abi>/libombrine.so; the Java shell compiled with javac
# (Java 8 language level, against android.jar) and dexed with d8; the
# manifest and icon linked with aapt2; zip, zipalign, apksigner. Build
# tools are used at build time only; nothing of them ships in the APK
# but the dex of our own Java code. See docs/building.md (Android).
#
# Environment:
#   ANDROID_SDK    SDK root with build-tools/$BUILD_TOOLS and platforms/$PLATFORM (required)
#   BUILD_TOOLS    pinned build-tools version (default 37.0.0)
#   PLATFORM       pinned platform (default android-37.0)
#   ABIS           ABIs to build (default "arm64-v8a x86_64")
#   OUT            output directory (default android/out in the repo; git-ignored)
#   VERSION_NAME   versionName (default: 0.0.0-dev)
#   VERSION_CODE   versionCode (default: 1)
#   KEYSTORE       signing keystore (default: ~/.config/ombrine/android-dev.p12, created if missing)
#   KS_ALIAS, KS_PASS   alias and apksigner password spec (default: dev key, pass:ombrine-dev)
#   SOURCE_DATE_EPOCH   timestamp for zip entries (default: the last commit's time, else 0)
#   GO             go command (default: go)
set -eu

repo=$(cd "$(dirname "$0")/.." && pwd)
: "${ANDROID_SDK:?set ANDROID_SDK to the Android SDK root}"
BUILD_TOOLS=${BUILD_TOOLS:-37.0.0}
PLATFORM=${PLATFORM:-android-37.0}
ABIS=${ABIS:-arm64-v8a x86_64}
OUT=${OUT:-$repo/android/out}
VERSION_NAME=${VERSION_NAME:-0.0.0-dev}
VERSION_CODE=${VERSION_CODE:-1}
GO=${GO:-go}
BT=$ANDROID_SDK/build-tools/$BUILD_TOOLS
AJ=$ANDROID_SDK/platforms/$PLATFORM/android.jar
for f in "$BT/aapt2" "$BT/d8" "$BT/zipalign" "$BT/apksigner" "$AJ"; do
  test -e "$f" || { echo "build.sh: missing $f (BUILD_TOOLS=$BUILD_TOOLS PLATFORM=$PLATFORM)" >&2; exit 1; }
done
command -v javac >/dev/null || { echo "build.sh: javac (a JDK, 17 or later) is required" >&2; exit 1; }
command -v zip >/dev/null || { echo "build.sh: zip is required" >&2; exit 1; }
if [ -z "${SOURCE_DATE_EPOCH:-}" ]; then
  SOURCE_DATE_EPOCH=$(git -C "$repo" log -1 --format=%ct 2>/dev/null || echo 0)
fi
export SOURCE_DATE_EPOCH

mkdir -p "$OUT"
# The same staging dirs every run, overwritten: the script deletes nothing,
# and only files written after $stamp go into the APK, so a class, resource
# or ABI left from an earlier run is never packaged.
stage=$OUT/stage; classes=$OUT/classes; res=$OUT/res; flat=$OUT/res-flat
stamp=$OUT/.build-start
mkdir -p "$stage" "$classes" "$res/mipmap-xxxhdpi" "$flat"
sleep 1 # a whole second between the stamp and older files (coarse mtimes)
touch "$stamp"
sleep 1

# 1. the Go browser, once per ABI
for abi in $ABIS; do
  case $abi in
    arm64-v8a) goos=android; goarch=arm64; tags= ;;
    # a static GOOS=linux binary (android/amd64 needs cgo); the tags leave
    # out the purego backends, which would make it need glibc's ld.so
    x86_64)    goos=linux;   goarch=amd64; tags="novaapi nogpu" ;;
    *) echo "build.sh: unsupported ABI $abi" >&2; exit 1 ;;
  esac
  mkdir -p "$stage/lib/$abi"
  echo "go build $goos/$goarch -> lib/$abi/libombrine.so"
  (cd "$repo" && CGO_ENABLED=0 GOOS=$goos GOARCH=$goarch "$GO" build -tags "$tags" -trimpath -buildvcs=false \
      -ldflags="-s -w -buildid=" -o "$stage/lib/$abi/libombrine.so" ./cmd/browser)
done

# 2. the Java shell
echo "javac + d8"
javac -nowarn -Xlint:-options -encoding UTF-8 -source 8 -target 8 -bootclasspath "$AJ" -d "$classes" \
    $(find "$repo/android/shell/src" -name '*.java' | sort)
"$BT/d8" --release --min-api 29 --lib "$AJ" --output "$stage" $(find "$classes" -name '*.class' -newer "$stamp" | LC_ALL=C sort)

# 3. manifest and resources
echo "aapt2"
cp "$repo/internal/brand/assets/icon-256.png" "$res/mipmap-xxxhdpi/ic_launcher.png"
cp -R "$repo/android/shell/res/." "$res/" # strings.xml (values, values-fr, values-es)
find "$res" -type f -newer "$stamp" | LC_ALL=C sort | while read -r f; do
  "$BT/aapt2" compile -o "$flat" "$f"
done
"$BT/aapt2" link --manifest "$repo/android/shell/AndroidManifest.xml" -I "$AJ" \
    --min-sdk-version 29 --target-sdk-version 37 \
    --version-code "$VERSION_CODE" --version-name "$VERSION_NAME" \
    -o "$OUT/unsigned.apk" $(find "$flat" -name '*.flat' -newer "$stamp" | LC_ALL=C sort)

# 4. dex and native libs into the APK, with fixed timestamps and order
echo "zip + zipalign"
files=$(cd "$stage" && { echo classes.dex; for abi in $ABIS; do echo "lib/$abi/libombrine.so"; done; } | LC_ALL=C sort)
(cd "$stage" && touch -h -d "@$SOURCE_DATE_EPOCH" $files && echo "$files" | zip -q -X -D "$OUT/unsigned.apk" -@)
"$BT/zipalign" -f -p 4 "$OUT/unsigned.apk" "$OUT/aligned.apk"

# 5. signing (APK Signature Scheme v2+v3; minSdk 29 needs no v1)
KS_ALIAS=${KS_ALIAS:-ombrine-dev}
KS_PASS=${KS_PASS:-pass:ombrine-dev}
if [ -z "${KEYSTORE:-}" ]; then
  KEYSTORE=$HOME/.config/ombrine/android-dev.p12
  if [ ! -f "$KEYSTORE" ]; then
    echo "creating the development signing key $KEYSTORE (never use it for releases)"
    mkdir -p "$(dirname "$KEYSTORE")"
    keytool -genkeypair -storetype PKCS12 -keystore "$KEYSTORE" -storepass ombrine-dev -keypass ombrine-dev \
        -alias ombrine-dev -keyalg EC -groupname secp256r1 -validity 10000 -dname "CN=Ombrine development" >/dev/null
  fi
fi
"$BT/apksigner" sign --ks "$KEYSTORE" --ks-key-alias "$KS_ALIAS" --ks-pass "$KS_PASS" \
    --v1-signing-enabled false --v2-signing-enabled true --v3-signing-enabled true \
    --out "$OUT/ombrine.apk" "$OUT/aligned.apk"
"$BT/apksigner" verify "$OUT/ombrine.apk"
cp "$OUT/aligned.apk" "$OUT/ombrine-unsigned.apk"
echo "unsigned (reproducible) sha256: $(sha256sum "$OUT/ombrine-unsigned.apk" | cut -d' ' -f1)"
ls -l "$OUT/ombrine.apk"
