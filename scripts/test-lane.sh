#!/usr/bin/env bash
set -euo pipefail

# Build, run, and check coverage for Go test lanes (unit, workflow, adapter)
# with separate compilation and execution steps.
#
# Usage:
#   scripts/test-lane.sh build <unit|workflow|adapter> <output-dir>
#   scripts/test-lane.sh run <unit|workflow|adapter> <output-dir>
#   scripts/test-lane.sh coverage <output-dir> <min-percent> <lane> [lane...]

usage() {
  cat >&2 <<EOF
Usage:
  $0 build <unit|workflow|adapter> <output-dir>
  $0 run <unit|workflow|adapter> <output-dir>
  $0 coverage <output-dir> <min-percent> <workflow|adapter> [workflow|adapter...]
EOF
  exit 2
}

validate_lane() {
  case "$1" in
    unit|workflow|adapter) ;;
    *) echo "Unsupported test lane: $1 (expected unit, workflow, or adapter)" >&2; exit 2 ;;
  esac
}

validate_coverage_lane() {
  case "$1" in
    workflow|adapter) ;;
    *) echo "Unsupported coverage lane: $1 (expected workflow or adapter)" >&2; exit 2 ;;
  esac
}

lane_collects_coverage() {
  [[ "$1" == "workflow" || "$1" == "adapter" ]]
}

lane_build_tag() {
  case "$1" in
    workflow) printf '%s' "${WORKFLOW_BUILD_TAG:-workflow}" ;;
    adapter) printf '%s' "${ADAPTER_BUILD_TAG:-adapter}" ;;
    *) printf '' ;;
  esac
}

lane_test_pattern() {
  case "$1" in
    workflow) printf '%s' "${WORKFLOW_TEST_PATTERN:-^TestIntegrationWorkflow}" ;;
    adapter) printf '%s' "${ADAPTER_TEST_PATTERN:-^TestIntegration(AdapterContract|BinaryE2E)}" ;;
    *) printf '' ;;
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
  )
  if lane_collects_coverage "$lane"; then
    args+=(
      -covermode=set
      -coverpkg=./...
      "-coverprofile=$lane_dir/base.cover"
    )
  fi

  local build_tag run_pattern
  build_tag="$(lane_build_tag "$lane")"
  run_pattern="$(lane_test_pattern "$lane")"
  if [[ -n "$build_tag" ]]; then
    args+=("-tags=$build_tag")
  fi
  if [[ -n "$run_pattern" ]]; then
    args+=(-run "$run_pattern")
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
  if lane_collects_coverage "$lane"; then
    printf 'Built %s instrumented %s test binaries.\n' "$count" "$lane"
  else
    printf 'Built %s %s test binaries.\n' "$count" "$lane"
  fi
}

cmd_run() {
  local lane="$1"
  local out_dir="$2"
  local lane_dir="$out_dir/$lane"
  local bin_dir="$lane_dir/bins"
  local cov_dir="$lane_dir/cov"
  local log_dir="$lane_dir/logs"
  local fail_dir="$lane_dir/failures"
  local collect_coverage=0
  if lane_collects_coverage "$lane"; then
    collect_coverage=1
  fi

  if [[ "$lane" == "adapter" ]]; then
    command -v git >/dev/null 2>&1 || {
      echo "Adapter tests require git; install Git or ensure git is on PATH." >&2
      exit 1
    }
    command -v bd >/dev/null 2>&1 || {
      echo "Beads adapter tests require bd; install Beads or ensure bd is on PATH." >&2
      exit 1
    }
  fi

  if [[ ! -d "$bin_dir" ]] || { [[ "$collect_coverage" -eq 1 ]] && [[ ! -f "$lane_dir/base.cover" ]]; }; then
    echo "Compiled $lane test binaries not found in $lane_dir; run build first." >&2
    exit 1
  fi

  rm -rf "$cov_dir" "$log_dir" "$fail_dir" "$out_dir/$lane.cover"
  mkdir -p "$log_dir" "$fail_dir"
  if [[ "$collect_coverage" -eq 1 ]]; then
    mkdir -p "$cov_dir"
  fi

  local goroot
  goroot="$(go env GOROOT)"
  local jobs="${GOMAXPROCS:-$(nproc 2>/dev/null || sysctl -n hw.ncpu 2>/dev/null || echo 4)}"
  local run_pattern
  run_pattern="$(lane_test_pattern "$lane")"

  export ORPHEUS_COVERAGE_RUN=1
  export PATH="$goroot/bin:$PATH"
  export ORPHEUS_RUN_BINDIR="$bin_dir"
  export ORPHEUS_RUN_COVDIR="$cov_dir"
  export ORPHEUS_RUN_COLLECT_COVERAGE="$collect_coverage"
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
    local pkg_log="$ORPHEUS_RUN_LOGDIR/$safe.log"

    local -a test_args=(
      -test.parallel=1
      -test.paniconexit0
      -test.timeout=10m0s
    )
    if [[ "$ORPHEUS_RUN_COLLECT_COVERAGE" -eq 1 ]]; then
      local pkg_cov="$ORPHEUS_RUN_COVDIR/$safe"
      mkdir -p "$pkg_cov"
      test_args+=("-test.gocoverdir=$pkg_cov")
    fi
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

  if [[ "$collect_coverage" -eq 1 ]]; then
    local profile="$out_dir/$lane.cover"
    cp -f "$lane_dir/base.cover" "$profile"

    local covdirs
    covdirs="$(find "$cov_dir" -name 'covmeta.*' -exec dirname {} \; | LC_ALL=C sort -u | paste -sd, -)"
    if [[ -n "$covdirs" ]]; then
      local run_cover="$lane_dir/run.cover"
      go tool covdata textfmt -i="$covdirs" -o="$run_cover"
      tail -n +2 "$run_cover" >>"$profile"
    fi
  fi
}

cmd_coverage() {
  local out_dir="$1"
  local threshold="$2"
  shift 2
  local -a lanes=("$@")

  if [[ "${#lanes[@]}" -eq 0 ]]; then
    usage
  fi

  local merged_profile="$out_dir/combined.cover"
  local header=""
  local lane profile first_line
  local -a profiles=()

  for lane in "${lanes[@]}"; do
    validate_coverage_lane "$lane"
    profile="$out_dir/$lane.cover"
    if [[ ! -f "$profile" ]]; then
      echo "Coverage profile not found at $profile; run $lane tests first." >&2
      exit 1
    fi
    first_line="$(head -n 1 "$profile")"
    if [[ -z "$first_line" ]]; then
      echo "Coverage profile $profile is empty." >&2
      exit 1
    fi
    if [[ -z "$header" ]]; then
      header="$first_line"
    elif [[ "$first_line" != "$header" ]]; then
      echo "Coverage profile mode mismatch in $profile: got '$first_line', want '$header'." >&2
      exit 1
    fi
    profiles+=("$profile")
  done

  printf '%s\n' "$header" >"$merged_profile"
  for profile in "${profiles[@]}"; do
    tail -n +2 "$profile" >>"$merged_profile"
  done

  local version="${GO_TEST_COVERAGE_VERSION:-v2.23.1}"
  if command -v go-test-coverage >/dev/null 2>&1 &&
    go-test-coverage --version 2>/dev/null | grep -Fxq "go-test-coverage $version"; then
    go-test-coverage --config=.testcoverage.yml --profile="$merged_profile" --threshold-total="$threshold"
  else
    go run "github.com/vladopajic/go-test-coverage/v2@${version}" \
      --config=.testcoverage.yml --profile="$merged_profile" --threshold-total="$threshold"
  fi
}

if [[ "$#" -lt 3 ]]; then
  usage
fi

subcommand="$1"
case "$subcommand" in
  build)
    [[ "$#" -eq 3 ]] || usage
    validate_lane "$2"
    cmd_build "$2" "$(resolve_output_dir "$3")"
    ;;
  run)
    [[ "$#" -eq 3 ]] || usage
    validate_lane "$2"
    cmd_run "$2" "$(resolve_output_dir "$3")"
    ;;
  coverage)
    [[ "$#" -ge 4 ]] || usage
    out_dir="$(resolve_output_dir "$2")"
    threshold="$3"
    shift 3
    cmd_coverage "$out_dir" "$threshold" "$@"
    ;;
  *)
    usage
    ;;
esac
