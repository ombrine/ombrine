#!/bin/sh
# scripts/pgo-profile.sh: regenerate cmd/browser/default.pgo, the CPU
# profile that go build uses for profile-guided optimization (PGO).
#
#   scripts/pgo-profile.sh [options] [EXTRA.pprof...]
#
# Refresh the profile before each release. See docs/building.md (PGO).
set -eu

usage() {
	cat <<'EOF'
Usage: scripts/pgo-profile.sh [options] [EXTRA.pprof...]

Builds cmd/perfbench without PGO, runs it once (the instrumented run,
which writes a CPU profile per step) on recorded pages, and merges those
profiles with the JavaScript-heavy ones into a single profile. Linux
only (perfbench is). It never deletes anything: its files go to a fresh
directory under WORKDIR, which it leaves behind.

EXTRA.pprof are CPU profiles of a JavaScript-heavy workload to merge in,
for example the pprof file that the browser_performance tool of the MCP
server returns with action=cpu_profile (docs/mcp.md). Without any, the
js package's benchmarks are profiled instead.

Options:
  -root DIR    perfbench data directory with the recorded archives
               (default: $HOME/.cache/perfbench; "perfbench record"
               fills it)
  -pages RE    perfbench scenarios and pages to profile (default:
               amazon-search, wikipedia-fr, lemonde, bbc-news, guardian,
               stripe, apple and bsky)
  -o FILE      output (default: cmd/browser/default.pgo)
  -w WORKDIR   where to make the work directory (default: $TMPDIR or /tmp)
  -h           print this help

Every profile goes through "go tool pprof -proto" with a binary argument,
which replaces the executable's path in the profile by a bare file name,
so no local directory name ends up in the output. The script then checks
that the output contains neither the home directory nor the repository
path. Environment: GO (go command, default go).
EOF
}

die() {
	printf 'pgo-profile.sh: %s\n' "$*" >&2
	exit 1
}

note() {
	printf '== %s\n' "$*" >&2
}

GO=${GO:-go}
repo=$(cd "$(dirname "$0")/.." && pwd)
root=$HOME/.cache/perfbench
pages='^(amazon-search|wikipedia-fr|lemonde|bbc-news|guardian|stripe|apple|bsky)$'
out=$repo/cmd/browser/default.pgo
workdir=${TMPDIR:-/tmp}

while [ $# -gt 0 ]; do
	case $1 in
	-root) [ $# -ge 2 ] || die "-root needs a value"; root=$2; shift 2 ;;
	-pages) [ $# -ge 2 ] || die "-pages needs a value"; pages=$2; shift 2 ;;
	-o) [ $# -ge 2 ] || die "-o needs a value"; out=$2; shift 2 ;;
	-w) [ $# -ge 2 ] || die "-w needs a value"; workdir=$2; shift 2 ;;
	-h | -help | --help) usage; exit 0 ;;
	--) shift; break ;;
	-*) die "unknown option $1 (-h for help)" ;;
	*) break ;;
	esac
done

[ "$(uname -s)" = Linux ] || die "perfbench runs on Linux only"
[ -d "$root/archives" ] || die "no recorded archives in $root/archives: run 'go run ./cmd/perfbench record' first, or pass -root"
for f in "$@"; do
	[ -f "$f" ] || die "no such profile: $f"
done
case $out in /*) ;; *) out=$(pwd)/$out ;; esac
extras=
for f in "$@"; do
	case $f in /*) ;; *) f=$(pwd)/$f ;; esac
	extras="$extras $f"
done

export CGO_ENABLED=0
mkdir -p "$workdir"
work=$(mktemp -d "$workdir/ombrine-pgo-XXXXXX")
work=$(cd "$work" && pwd)
mkdir -p "$work/bin" "$work/scrubbed"
note "work directory $work (not removed)"

# Profile builds without PGO, so the profile describes the plain code.
note "building perfbench (-pgo=off)"
(cd "$repo" && "$GO" build -trimpath -pgo=off -o "$work/bin/perfbench" ./cmd/perfbench)

# scrub OUT BINARY PROFILE...: merge PROFILEs into OUT, with the main
# executable's path replaced by BINARY's bare name.
scrub() {
	o=$1 b=$2
	shift 2
	(cd "$work/bin" && "$GO" tool pprof -proto -output "$o" "$b" "$@") >/dev/null 2>&1 ||
		die "go tool pprof failed on $*"
}

note "perfbench on $pages (one instrumented run each)"
"$work/bin/perfbench" run -root "$root" -browsers ours -runs 1 -filter "$pages" -out "$work/pages" >&2
set -- "$work"/pages/*/ours-cpu-0-step*.pprof
[ -f "$1" ] || die "perfbench wrote no CPU profiles under $work/pages"
note "pages: $# step profiles"
scrub "$work/scrubbed/pages.pprof" perfbench "$@"

if [ -n "$extras" ]; then
	i=0
	for f in $extras; do
		i=$((i + 1))
		scrub "$work/scrubbed/extra-$i.pprof" perfbench "$f"
	done
	note "merged $i extra profile(s)"
else
	note "profiling the js benchmarks"
	(cd "$repo" && "$GO" test -c -trimpath -pgo=off -o "$work/bin/js.test" ./js)
	(cd "$repo/js" && "$work/bin/js.test" -test.run '^$' \
		-test.bench 'Fib27|GlobalLoop|ClassAlloc|StringConcat|ArrayJoin|Shape|ForIn|LooseEq|Switch' \
		-test.benchtime 3x -test.cpuprofile "$work/js-bench.pprof" >"$work/js-bench.txt")
	scrub "$work/scrubbed/js.pprof" js.test "$work/js-bench.pprof"
fi

"$GO" tool pprof -proto -output "$work/default.pgo" "$work"/scrubbed/*.pprof >/dev/null 2>&1 ||
	die "go tool pprof could not merge the profiles"
for p in "$HOME" "$repo" "$work"; do
	if gzip -dc "$work/default.pgo" | grep -a -q -F "$p"; then
		die "$work/default.pgo contains the local path $p: not copied"
	fi
done
cat "$work/default.pgo" >"$out"
note "wrote $out ($(wc -c <"$out" | tr -d ' ') bytes)"
"$GO" tool pprof -top -nodecount=10 "$out" 2>/dev/null | sed -n '1,16p' >&2 || true
