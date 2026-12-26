#!/bin/sh
# ios/test_sim.sh: end-to-end iOS Simulator test for the Ombrine iOS shell.
#
#   ios/test_sim.sh                    # tests ios/out/build/iphonesimulator/Ombrine.app
#   EXPECT_STUB=1 ios/test_sim.sh      # also verifies stub status file & RGBA swatches
#   SIM_NAME="iPhone 17e" ios/test_sim.sh
#
# Checks:
#   1. Boots simulator (or uses SIM_UDID), installs and launches org.ombrine.browser.
#   2. Captures portrait screenshot via `xcrun simctl io screenshot` and verifies
#      a valid PNG with rendered multi-color content (not blank).
#   3. Rotates to landscape and back to portrait, verifying resize, buffer
#      generation switch, and landscape/portrait screenshots.
#   4. Toggles dark/light appearance and triggers a memory warning.
#   5. Sends app to background (launches Preferences), waits, returns Ombrine to
#      foreground, verifies the exact PID survived and renders cleanly after resume.
#   6. Terminates app and shuts down the simulator if this script booted it.
set -eu

repo=$(cd "$(dirname "$0")/.." && pwd)
APP_PATH=${APP_PATH:-$repo/ios/out/build/iphonesimulator/Ombrine.app}
BUNDLE_ID=${BUNDLE_ID:-org.ombrine.browser}
SIM_NAME=${SIM_NAME:-iPhone 17e}
SIM_UDID=${SIM_UDID:-}
SHOT_DIR=${SHOT_DIR:-$repo/ios/out/sim-test}
EXPECT_STUB=${EXPECT_STUB:-0}

test -d "$APP_PATH" || { echo "test_sim.sh: missing $APP_PATH (run TARGETS=sim ios/build.sh first)" >&2; exit 1; }
command -v xcrun >/dev/null || { echo "test_sim.sh: xcrun is required" >&2; exit 1; }
command -v python3 >/dev/null || { echo "test_sim.sh: python3 is required" >&2; exit 1; }

mkdir -p "$SHOT_DIR"

if [ -z "$SIM_UDID" ]; then
  SIM_UDID=$(python3 - "$SIM_NAME" <<'PY'
import json, subprocess, sys
want = sys.argv[1]
data = json.loads(subprocess.check_output(["xcrun", "simctl", "list", "devices", "available", "-j"]))
fallback = ""
for runtime, devs in data.get("devices", {}).items():
    if "iOS" not in runtime:
        continue
    for d in devs:
        if not d.get("isAvailable"):
            continue
        if d.get("name") == want:
            print(d["udid"])
            sys.exit(0)
        if not fallback and "iPhone" in d.get("name", ""):
            fallback = d["udid"]
if fallback:
    print(fallback)
    sys.exit(0)
sys.exit(1)
PY
)
fi

test -n "$SIM_UDID" || { echo "test_sim.sh: no available iOS simulator found" >&2; exit 1; }
echo "simulator UDID: $SIM_UDID"

WAS_BOOTED=0
if xcrun simctl list devices | grep "$SIM_UDID" | grep -q "(Booted)"; then
  WAS_BOOTED=1
fi

cleanup() {
  xcrun simctl terminate "$SIM_UDID" "$BUNDLE_ID" >/dev/null 2>&1 || true
  if [ "$WAS_BOOTED" = "0" ]; then
    xcrun simctl shutdown "$SIM_UDID" >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT INT TERM

if [ "$WAS_BOOTED" = "0" ]; then
  echo "booting simulator $SIM_UDID..."
  xcrun simctl boot "$SIM_UDID"
fi
xcrun simctl bootstatus "$SIM_UDID" -b

# Reset appearance to light before testing.
xcrun simctl ui "$SIM_UDID" appearance light >/dev/null 2>&1 || true

echo "installing $APP_PATH..."
xcrun simctl terminate "$SIM_UDID" "$BUNDLE_ID" >/dev/null 2>&1 || true
xcrun simctl uninstall "$SIM_UDID" "$BUNDLE_ID" >/dev/null 2>&1 || true
xcrun simctl install "$SIM_UDID" "$APP_PATH"

launch_and_pid() {
  out=$(xcrun simctl launch "$SIM_UDID" "$BUNDLE_ID")
  echo "$out" | awk '{print $NF}'
}

check_alive() {
  pid="$1"
  label="$2"
  if ! kill -0 "$pid" 2>/dev/null; then
    echo "FAIL: app process $pid died during $label" >&2
    exit 1
  fi
}

check_screenshot() {
  png="$1"
  label="$2"
  check_rgb="$3"
  xcrun simctl io "$SIM_UDID" screenshot "$png" >/dev/null
  python3 - "$png" "$label" "$check_rgb" <<'PY'
import struct, sys, zlib

path, label, check_rgb = sys.argv[1], sys.argv[2], sys.argv[3] == "1"
with open(path, "rb") as f:
    raw = f.read()
assert raw[:8] == b"\x89PNG\r\n\x1a\n", f"{label}: not a PNG"
pos = 8
idat = bytearray()
w = h = ct = 0
while pos < len(raw):
    ln, typ = struct.unpack(">I4s", raw[pos:pos+8])
    chunk = raw[pos+8:pos+8+ln]
    pos += 12 + ln
    if typ == b"IHDR":
        w, h, bd, ct, _, _, inter = struct.unpack(">IIBBBBB", chunk)
        assert bd == 8 and inter == 0, f"{label}: unexpected PNG format"
    elif typ == b"IDAT":
        idat.extend(chunk)
    elif typ == b"IEND":
        break

bpp = 4 if ct == 6 else (3 if ct == 2 else 0)
assert bpp in (3, 4), f"{label}: unsupported color type {ct}"
scan = zlib.decompress(bytes(idat))
stride = w * bpp
recon = bytearray(h * stride)
def paeth(a, b, c):
    p = a + b - c
    pa, pb, pc = abs(p - a), abs(p - b), abs(p - c)
    return a if (pa <= pb and pa <= pc) else (b if pb <= pc else c)

si = 0
for y in range(h):
    ft = scan[si]; si += 1
    row = scan[si:si+stride]; si += stride
    off = y * stride
    if ft == 0:
        recon[off:off+stride] = row
    else:
        for x in range(stride):
            a = recon[off + x - bpp] if x >= bpp else 0
            b = recon[off - stride + x] if y > 0 else 0
            c = recon[off - stride + x - bpp] if (y > 0 and x >= bpp) else 0
            v = row[x]
            if ft == 1: r = (v + a) & 0xff
            elif ft == 2: r = (v + b) & 0xff
            elif ft == 3: r = (v + ((a + b) >> 1)) & 0xff
            elif ft == 4: r = (v + paeth(a, b, c)) & 0xff
            else: raise ValueError(ft)
            recon[off + x] = r

colors = set()
saw_red = saw_green = saw_blue = False
for y in range(h // 10, (h * 9) // 10, max(1, h // 60)):
    off = y * stride
    for x in range(w // 20, (w * 19) // 20, max(1, w // 40)):
        i = off + x * bpp
        r, g, b = recon[i], recon[i+1], recon[i+2]
        colors.add((r >> 4, g >> 4, b >> 4))
        if r > 200 and g < 40 and b < 40: saw_red = True
        if g > 200 and r < 40 and b < 40: saw_green = True
        if b > 200 and r < 40 and g < 40: saw_blue = True

print(f"{label}: {w}x{h} PNG, {len(colors)} quantized colors (R={saw_red} G={saw_green} B={saw_blue})")
assert len(colors) >= 3, f"{label}: screenshot looks blank/uniform ({len(colors)} colors)"
if check_rgb:
    assert saw_red and saw_green and saw_blue, f"{label}: RGBA calibration swatches missing (R={saw_red} G={saw_green} B={saw_blue})"
PY
}

echo "launching $BUNDLE_ID..."
PID=$(launch_and_pid)
echo "app PID: $PID"
sleep 3
check_alive "$PID" "initial launch"
check_screenshot "$SHOT_DIR/01-portrait.png" "portrait" "$EXPECT_STUB"

# Rotation check (portrait -> landscape -> portrait) via simulator Darwin notification.
echo "rotating to landscape..."
xcrun simctl spawn "$SIM_UDID" notifyutil -p org.ombrine.test.rotate.landscape >/dev/null 2>&1 || true
sleep 2
check_alive "$PID" "landscape rotation"
check_screenshot "$SHOT_DIR/02-landscape.png" "landscape" "$EXPECT_STUB"

if [ "$EXPECT_STUB" = "1" ]; then
  CONTAINER=$(xcrun simctl get_app_container "$SIM_UDID" "$BUNDLE_ID" data)
  STATUS="$CONTAINER/Library/Caches/Ombrine/stub-status.txt"
  echo "stub status in landscape:"
  cat "$STATUS"
  case "$SIM_NAME" in
    *iPad*)
      # Multitasking iPads ignore programmatic requestGeometryUpdate; verify app stayed alive.
      ;;
    *)
      grep -q "^orientation=2$" "$STATUS" || { echo "FAIL: expected orientation=2 in landscape" >&2; exit 1; }
      UNMAPPED=$(awk -F= '/^unmapped_old_gens=/{print $2}' "$STATUS")
      test "${UNMAPPED:-0}" -ge 1 || { echo "FAIL: expected old buffer generation unmapped after resize, got $UNMAPPED" >&2; exit 1; }
      ;;
  esac
fi

echo "rotating back to portrait..."
xcrun simctl spawn "$SIM_UDID" notifyutil -p org.ombrine.test.rotate.portrait >/dev/null 2>&1 || true
sleep 2
check_alive "$PID" "portrait rotation"

# Rapid resize + rotation stress test (catches mmap use-after-unmap and
# present()/detachForBackground() races).
echo "running rapid resize/rotation stress burst..."
xcrun simctl spawn "$SIM_UDID" notifyutil -p org.ombrine.test.resize.stress >/dev/null 2>&1 || true
for _ in 1 2 3; do
  sleep 0.2
  xcrun simctl spawn "$SIM_UDID" notifyutil -p org.ombrine.test.rotate.landscape >/dev/null 2>&1 || true
  sleep 0.2
  xcrun simctl spawn "$SIM_UDID" notifyutil -p org.ombrine.test.rotate.portrait >/dev/null 2>&1 || true
done
sleep 2
check_alive "$PID" "rapid resize/rotation stress"
check_screenshot "$SHOT_DIR/02b-stress.png" "post-stress" "$EXPECT_STUB"

if [ "$EXPECT_STUB" = "1" ]; then
  CONTAINER=$(xcrun simctl get_app_container "$SIM_UDID" "$BUNDLE_ID" data)
  STATUS="$CONTAINER/Library/Caches/Ombrine/stub-status.txt"
  echo "stub status after resize/rotation stress:"
  cat "$STATUS"
  DUPS=$(awk -F= '/^duplicate_acks=/{print $2}' "$STATUS")
  test "${DUPS:-1}" -eq 0 || { echo "FAIL: duplicate_acks=$DUPS during stress test" >&2; exit 1; }
  UNMAPPED=$(awk -F= '/^unmapped_old_gens=/{print $2}' "$STATUS")
  test "${UNMAPPED:-0}" -ge 6 || { echo "FAIL: expected >= 6 unmapped generations during resize stress, got $UNMAPPED" >&2; exit 1; }
fi

# Dark mode check
echo "toggling dark appearance..."
xcrun simctl ui "$SIM_UDID" appearance dark >/dev/null 2>&1 || true
sleep 2
check_alive "$PID" "dark mode"
check_screenshot "$SHOT_DIR/03-dark.png" "dark" "$EXPECT_STUB"
xcrun simctl ui "$SIM_UDID" appearance light >/dev/null 2>&1 || true
sleep 1

# Memory warning check
echo "triggering memory warning..."
xcrun simctl spawn "$SIM_UDID" notifyutil -p org.ombrine.test.memwarn >/dev/null 2>&1 || true
sleep 1
check_alive "$PID" "memory warning"

# Background / foreground lifecycle check
echo "testing background -> foreground..."
xcrun simctl launch "$SIM_UDID" com.apple.Preferences >/dev/null 2>&1 || true
sleep 2
check_alive "$PID" "background"

if [ "$EXPECT_STUB" = "1" ]; then
  CONTAINER=$(xcrun simctl get_app_container "$SIM_UDID" "$BUNDLE_ID" data)
  STATUS="$CONTAINER/Library/Caches/Ombrine/stub-status.txt"
  case "$SIM_NAME" in
    *iPad*) ;;
    *)
      grep -q "^visible=0$" "$STATUS" || { echo "FAIL: expected visible=0 while backgrounded" >&2; exit 1; }
      ;;
  esac
fi

PID2=$(launch_and_pid)
sleep 2
check_alive "$PID" "foreground resume"
if [ "$PID2" != "$PID" ]; then
  echo "FAIL: app restarted on foreground (old PID=$PID new PID=$PID2)" >&2
  exit 1
fi
check_screenshot "$SHOT_DIR/04-resumed.png" "resumed" "$EXPECT_STUB"

if [ "$EXPECT_STUB" = "1" ]; then
  CONTAINER=$(xcrun simctl get_app_container "$SIM_UDID" "$BUNDLE_ID" data)
  STATUS="$CONTAINER/Library/Caches/Ombrine/stub-status.txt"
  echo "final stub status ($STATUS):"
  cat "$STATUS"
  grep -q "^visible=1$" "$STATUS" || { echo "FAIL: expected visible=1 after resume" >&2; exit 1; }
  grep -q "^orientation=1$" "$STATUS" || { echo "FAIL: expected orientation=1 after returning to portrait" >&2; exit 1; }
  WARNS=$(awk -F= '/^mem_warnings=/{print $2}' "$STATUS")
  test "${WARNS:-0}" -ge 1 || { echo "FAIL: expected mem_warnings >= 1, got $WARNS" >&2; exit 1; }
  DUPS=$(awk -F= '/^duplicate_acks=/{print $2}' "$STATUS")
  test "${DUPS:-1}" -eq 0 || { echo "FAIL: expected duplicate_acks=0, got $DUPS" >&2; exit 1; }
  case "$SIM_NAME" in
    *iPad*) ;;
    *)
      UNMAPPED=$(awk -F= '/^unmapped_old_gens=/{print $2}' "$STATUS")
      test "${UNMAPPED:-0}" -ge 6 || { echo "FAIL: expected >= 6 old buffer generations unmapped after stress + rotation, got $UNMAPPED" >&2; exit 1; }
      ;;
  esac
  FRAMES=$(awk -F= '/^frames=/{print $2}' "$STATUS")
  test "${FRAMES:-0}" -ge 3 || { echo "FAIL: expected >= 3 frames rendered, got $FRAMES" >&2; exit 1; }
fi

echo "PASS: simulator test succeeded (PID $PID survived launch, landscape/portrait rotation, dark mode, memory warning, and background/foreground)"
