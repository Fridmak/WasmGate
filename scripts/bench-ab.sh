#!/usr/bin/env bash
# Interleaved A/B benchmark runner for the measurement protocol (section 8.2).
#
# Both sides are measured in the same session, round by round, with the order
# alternating A,B,B,A,... so that drift on the stand does not become a
# difference. Each side is a worktree: `go test -bench` measures the Go code in
# a directory, not a binary, so the baseline and the candidate must be checked
# out separately before the run.
#
# Usage:
#   scripts/bench-ab.sh --baseline <worktree|label> --candidate <worktree|label> \
#       [--rounds N] [--out FILE] [--bench REGEX]
#
# Pass directories for a real A/B run (a label runs A/A on the current tree,
# which is what the noise band of section 8.3 needs):
#   git worktree add ../wasmgate-base <baseline-commit>
#   scripts/bench-ab.sh --baseline ../wasmgate-base --candidate . --rounds 10
set -euo pipefail

ROUNDS=10
OUT=""
BENCH='BenchmarkThroughput|BenchmarkHeadersBody|BenchmarkRelayLatency|BenchmarkConnHotPath|BenchmarkOnEventNoop|BenchmarkReadSizes'
BASELINE=""
CANDIDATE=""

usage() {
  cat <<'EOF'
Usage: scripts/bench-ab.sh --baseline <worktree|label> --candidate <worktree|label> [options]

  --baseline <path>   Worktree with the baseline code, or a label for an A/A run.
  --candidate <path>  Worktree with the candidate code, or a label for an A/A run.
  --rounds N          Interleaved rounds (default 10; section 8.2 asks for >= 10).
  --out FILE          Raw log (default benchmarks/ab-<UTC timestamp>.txt).
                      Two benchstat inputs are written beside it:
                      FILE.baseline.txt and FILE.candidate.txt.
  --bench REGEX       Benchmark selection passed to `go test -bench`
                      (default: the L4 rows of section 8.4 plus the P0 rows).
  -h, --help          Print this help.

GOMAXPROCS and GOGC pin the run; both are printed in the output header and can
be overridden through the environment. benchstat is not invoked: the script
prints the command to run when the tool is installed.
EOF
}

die() {
  echo "bench-ab: $*" >&2
  exit 2
}

while [ $# -gt 0 ]; do
  case "$1" in
    --baseline)
      [ $# -ge 2 ] || die "--baseline requires a value"
      BASELINE=$2
      shift 2
      ;;
    --candidate)
      [ $# -ge 2 ] || die "--candidate requires a value"
      CANDIDATE=$2
      shift 2
      ;;
    --rounds)
      [ $# -ge 2 ] || die "--rounds requires a value"
      ROUNDS=$2
      shift 2
      ;;
    --out)
      [ $# -ge 2 ] || die "--out requires a value"
      OUT=$2
      shift 2
      ;;
    --bench)
      [ $# -ge 2 ] || die "--bench requires a value"
      BENCH=$2
      shift 2
      ;;
    -h | --help)
      usage
      exit 0
      ;;
    *)
      die "unknown argument: $1 (try --help)"
      ;;
  esac
done

[ -n "$BASELINE" ] || die "--baseline is required"
[ -n "$CANDIDATE" ] || die "--candidate is required"
[ -n "$BENCH" ] || die "--bench must not be empty"
case "$ROUNDS" in
  '' | *[!0-9]*) die "--rounds must be a positive integer, got '$ROUNDS'" ;;
esac
[ "$ROUNDS" -gt 0 ] || die "--rounds must be positive"

# resolve_dir prints the absolute path of a worktree argument, an empty string
# for a label, and rejects a file: a binary cannot be A/B benchmarked by
# `go test -bench`.
resolve_dir() {
  local arg=$1
  if [ -d "$arg" ]; then
    (CDPATH= cd -- "$arg" && pwd)
    return 0
  fi
  if [ -f "$arg" ]; then
    die "a binary or file cannot be A/B benchmarked: 'go test -bench' measures the Go code in a worktree, not an executable. Check the baseline out in a separate worktree (git worktree add ../wasmgate-base <commit>) and pass that directory as --baseline; pass the candidate worktree (or '.') as --candidate."
  fi
  echo ""
}

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "$SCRIPT_DIR/.." && pwd)

BASE_DIR=$(resolve_dir "$BASELINE")
CAND_DIR=$(resolve_dir "$CANDIDATE")
BASE_KIND=dir
CAND_KIND=dir
if [ -z "$BASE_DIR" ]; then
  BASE_DIR=$REPO_ROOT
  BASE_KIND=label
fi
if [ -z "$CAND_DIR" ]; then
  CAND_DIR=$REPO_ROOT
  CAND_KIND=label
fi

for dir in "$BASE_DIR" "$CAND_DIR"; do
  [ -f "$dir/go.mod" ] || die "'$dir' is not a Go module root (no go.mod)"
done

BASE_MODULE=$(head -n 1 "$BASE_DIR/go.mod")
CAND_MODULE=$(head -n 1 "$CAND_DIR/go.mod")
[ "$BASE_MODULE" = "$CAND_MODULE" ] ||
  die "the sides are different modules: '$BASE_MODULE' vs '$CAND_MODULE'"

if [ "$BASE_KIND" = "label" ] && [ "$CAND_KIND" = "label" ]; then
  echo "bench-ab: both sides are labels, so this is an A/A run on the current tree" >&2
  echo "bench-ab: use its spread as the noise band of section 8.3" >&2
fi
if [ "$BASE_DIR" = "$CAND_DIR" ]; then
  echo "bench-ab: warning: both sides resolve to $BASE_DIR; this run is A/A" >&2
fi

DEFAULT_PROCS=$(getconf _NPROCESSORS_ONLN 2>/dev/null || nproc 2>/dev/null || echo 1)
GOMAXPROCS=${GOMAXPROCS:-$DEFAULT_PROCS}
GOGC=${GOGC:-100}
export GOMAXPROCS GOGC

if [ -z "$OUT" ]; then
  OUT="$REPO_ROOT/benchmarks/ab-$(date -u +%Y%m%dT%H%M%SZ).txt"
fi
mkdir -p "$(dirname -- "$OUT")"
OUT=$(CDPATH= cd -- "$(dirname -- "$OUT")" && pwd)/$(basename -- "$OUT")

BASE_OUT="$OUT.baseline.txt"
CAND_OUT="$OUT.candidate.txt"
: >"$OUT"
: >"$BASE_OUT"
: >"$CAND_OUT"

{
  echo "# bench-ab.sh: interleaved A/B run (measurement protocol, section 8.2)"
  echo "# date: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "# goos: $(go env GOOS) goarch: $(go env GOARCH)"
  echo "# go version: $(go version)"
  echo "# cpu: ${PROCESSOR_IDENTIFIER:-$(uname -m)}"
  echo "# GOMAXPROCS=$GOMAXPROCS GOGC=$GOGC"
  echo "# bench: $BENCH"
  echo "# rounds: $ROUNDS"
  echo "# baseline: $BASELINE (dir $BASE_DIR)"
  echo "# candidate: $CANDIDATE (dir $CAND_DIR)"
} >>"$OUT"

run_side() {
  local side=$1 dir=$2 label=$3 round=$4 side_out=$5
  local tmp
  tmp=$(mktemp)
  {
    echo
    echo "# round=$round side=$side label=$label dir=$dir"
  } >>"$OUT"
  if ! go -C "$dir" test -run '^$' -bench "$BENCH" -benchmem -count 1 -trimpath \
    -timeout 30m ./... >"$tmp" 2>&1; then
    cat "$tmp" >>"$OUT"
    rm -f "$tmp"
    die "round $round ($side) failed; output is in $OUT. A failed run is not a result (section 8.4)."
  fi
  cat "$tmp" >>"$OUT"
  cat "$tmp" >>"$side_out"
  rm -f "$tmp"
}

round=1
while [ "$round" -le "$ROUNDS" ]; do
  if [ $((round % 2)) -eq 1 ]; then
    run_side baseline "$BASE_DIR" "$BASELINE" "$round" "$BASE_OUT"
    run_side candidate "$CAND_DIR" "$CANDIDATE" "$round" "$CAND_OUT"
  else
    run_side candidate "$CAND_DIR" "$CANDIDATE" "$round" "$CAND_OUT"
    run_side baseline "$BASE_DIR" "$BASELINE" "$round" "$BASE_OUT"
  fi
  round=$((round + 1))
done

echo "bench-ab: raw log        $OUT"
echo "bench-ab: baseline input $BASE_OUT"
echo "bench-ab: candidate input $CAND_OUT"
if command -v benchstat >/dev/null 2>&1; then
  echo "bench-ab: compare with: benchstat \"$BASE_OUT\" \"$CAND_OUT\""
else
  echo "bench-ab: benchstat not found; install it with:"
  echo "  go install golang.org/x/perf/cmd/benchstat@latest"
  echo "then compare: benchstat \"$BASE_OUT\" \"$CAND_OUT\""
fi
