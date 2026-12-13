#!/usr/bin/env bash
set -euo pipefail

# Build, run, and check coverage for a Go test lane (unit or integration)
# with separate compilation and execution steps.
#
# Usage:
#   scripts/test-lane.sh build <unit|integration> <output-dir>
#   scripts/test-lane.sh run <unit|integration> <output-dir>
#   scripts/test-lane.sh coverage <unit|integration> <output-dir> <min-percent>

usage() {
  echo "Usage: $0 <build|run|coverage> <unit|integration> <output-dir> [min-percent]" >&2
  exit 2
}

validate_lane() {
  case "$1" in
    unit|integration) ;;
    *) echo "Unsupported test lane: $1 (expected unit or integration)" >&2; exit 2 ;;
  esac
}

resolve_output_dir() {
  local dir="$1"
  mkdir -p "$dir"
  (cd "$dir" && pwd)
}

cmd_build() {
  local lane="$1"
  local out_dir="$2"
  local lane_dir="$out_dir/$lane"
  local bin_dir="$lane_dir/bins"
  local helper_dir="$lane_dir/helper"
  local build_log="$lane_dir/build.log"
  local repo_root="$PWD"

  rm -rf "$lane_dir"
  mkdir -p "$bin_dir" "$helper_dir"

  cat >"$helper_dir/orpheus-capture-test" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
bin="$1"
rel="${PWD#"$ORPHEUS_REPO_ROOT"/}"
if [[ "$rel" == "$ORPHEUS_REPO_ROOT" ]]; then
  rel="."
fi
mkdir -p "$ORPHEUS_BIN_DIR/$rel"
cp -f "$bin" "$ORPHEUS_BIN_DIR/$rel/pkg.test"
EOF
  chmod +x "$helper_dir/orpheus-capture-test"

  local -a args=(
    -exec=orpheus-capture-test
    -count=1
    -covermode=set
    -coverpkg=./...
    "-coverprofile=$lane_dir/base.cover"
  )
  if [[ "$lane" == "integration" ]]; then
    args+=("-tags=${INTEGRATION_BUILD_TAG:-integration}" -run "${INTEGRATION_TEST_PATTERN:-^TestIntegration}")
  fi

  local status=0
  PATH="$helper_dir:$PATH" \
  ORPHEUS_REPO_ROOT="$repo_root" \
  ORPHEUS_BIN_DIR="$bin_dir" \
    go test "${args[@]}" ./... >"$build_log" 2>&1 || status=$?

  if [[ "$status" -ne 0 ]]; then
    cat "$build_log" >&2
    exit "$status"
  fi

  local count
  count="$(find "$bin_dir" -name 'pkg.test' | wc -l | tr -d ' ')"
  printf 'Built %s instrumented %s test binaries.\n' "$count" "$lane"
}

cmd_run() {
  local lane="$1"
  local out_dir="$2"
  local lane_dir="$out_dir/$lane"
  local bin_dir="$lane_dir/bins"
  local cov_dir="$lane_dir/cov"
  local log_dir="$lane_dir/logs"
  local fail_dir="$lane_dir/failures"

  if [[ "$lane" == "integration" ]]; then
    command -v bd >/dev/null 2>&1 || {
      echo "Beads integration tests require bd; install Beads or ensure bd is on PATH." >&2
      exit 1
    }
  fi

  if [[ ! -d "$bin_dir" || ! -f "$lane_dir/base.cover" ]]; then
    echo "Compiled $lane test binaries not found in $lane_dir; run build first." >&2
    exit 1
  fi

  rm -rf "$cov_dir" "$log_dir" "$fail_dir" "$out_dir/$lane.cover"
  mkdir -p "$cov_dir" "$log_dir" "$fail_dir"

  local goroot
  goroot="$(go env GOROOT)"
  local jobs="${GOMAXPROCS:-$(nproc 2>/dev/null || sysctl -n hw.ncpu 2>/dev/null || echo 4)}"
  local run_pattern=""
  if [[ "$lane" == "integration" ]]; then
    run_pattern="${INTEGRATION_TEST_PATTERN:-^TestIntegration}"
  fi

  export ORPHEUS_COVERAGE_RUN=1
  export PATH="$goroot/bin:$PATH"
  export ORPHEUS_RUN_BINDIR="$bin_dir"
  export ORPHEUS_RUN_COVDIR="$cov_dir"
  export ORPHEUS_RUN_LOGDIR="$log_dir"
  export ORPHEUS_RUN_FAILDIR="$fail_dir"
  export ORPHEUS_RUN_PATTERN="$run_pattern"

  run_one() {
    local bin="$1"
    local rel="${bin#"$ORPHEUS_RUN_BINDIR"/}"
    rel="${rel%/pkg.test}"
    local safe="${rel//\//__}"
    if [[ "$safe" == "." ]]; then
      safe="root"
    fi
    local pkg_cov="$ORPHEUS_RUN_COVDIR/$safe"
    local pkg_log="$ORPHEUS_RUN_LOGDIR/$safe.log"
    mkdir -p "$pkg_cov"

    local -a test_args=(
      -test.parallel=1
      -test.paniconexit0
      -test.timeout=10m0s
      "-test.gocoverdir=$pkg_cov"
    )
    if [[ -n "$ORPHEUS_RUN_PATTERN" ]]; then
      test_args+=("-test.run=$ORPHEUS_RUN_PATTERN")
    fi

    local status=0
    (cd "$rel" && "$bin" "${test_args[@]}") >"$pkg_log" 2>&1 || status=$?

    if [[ "$status" -ne 0 ]]; then
      printf '%s\n' "$rel" >"$ORPHEUS_RUN_FAILDIR/$safe"
      printf 'FAIL\t%s\n' "$rel"
    elif ! grep -q '^testing: warning: no tests to run$' "$pkg_log"; then
      printf 'ok\t%s\n' "$rel"
    fi
  }
  export -f run_one

  find "$bin_dir" -name 'pkg.test' | LC_ALL=C sort | tr '\n' '\0' | \
    xargs -0 -P "$jobs" -n 1 bash -c 'run_one "$1"' _

  local failed=0
  while IFS= read -r marker; do
    failed=1
    local rel safe
    rel="$(cat "$marker")"
    safe="$(basename "$marker")"
    printf '\n=== FAIL %s ===\n' "$rel"
    cat "$log_dir/$safe.log"
  done < <(find "$fail_dir" -mindepth 1 -maxdepth 1 -type f | LC_ALL=C sort)

  if [[ "$failed" -ne 0 ]]; then
    return 1
  fi

  local profile="$out_dir/$lane.cover"
  cp -f "$lane_dir/base.cover" "$profile"

  local covdirs
  covdirs="$(find "$cov_dir" -name 'covmeta.*' -exec dirname {} \; | LC_ALL=C sort -u | paste -sd, -)"
  if [[ -n "$covdirs" ]]; then
    local run_cover="$lane_dir/run.cover"
    go tool covdata textfmt -i="$covdirs" -o="$run_cover"
    tail -n +2 "$run_cover" >>"$profile"
  fi
}

cmd_coverage() {
  local lane="$1"
  local out_dir="$2"
  local threshold="$3"
  local profile="$out_dir/$lane.cover"

  if [[ ! -f "$profile" ]]; then
    echo "Coverage profile not found at $profile; run tests first." >&2
    exit 1
  fi

  local version="${GO_TEST_COVERAGE_VERSION:-v2.23.1}"
  if command -v go-test-coverage >/dev/null 2>&1 &&
    go-test-coverage --version 2>/dev/null | grep -Fxq "go-test-coverage $version"; then
    go-test-coverage --config=.testcoverage.yml --profile="$profile" --threshold-total="$threshold"
  else
    go run "github.com/vladopajic/go-test-coverage/v2@${version}" \
      --config=.testcoverage.yml --profile="$profile" --threshold-total="$threshold"
  fi
}

if [[ "$#" -lt 3 ]]; then
  usage
fi

subcommand="$1"
lane="$2"
out_dir="$(resolve_output_dir "$3")"
validate_lane "$lane"

case "$subcommand" in
  build)
    [[ "$#" -eq 3 ]] || usage
    cmd_build "$lane" "$out_dir"
    ;;
  run)
    [[ "$#" -eq 3 ]] || usage
    cmd_run "$lane" "$out_dir"
    ;;
  coverage)
    [[ "$#" -eq 4 ]] || usage
    cmd_coverage "$lane" "$out_dir" "$4"
    ;;
  *)
    usage
    ;;
esac
