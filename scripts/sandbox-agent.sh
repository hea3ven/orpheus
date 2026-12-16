#!/usr/bin/env bash
set -euo pipefail

case "${ORPHEUS_AGENT_PURPOSE:?missing sandbox agent purpose}" in
  implementation)
    echo "Simulated implementation: recording $ORPHEUS_TASK_ID in CHANGELOG.md"
    printf -- '- Simulated implementation for %s\n' "$ORPHEUS_TASK_ID" >> CHANGELOG.md
    exec orpheus agent done \
      --commit-subject 'docs: record a simulated implementation in the changelog' \
      --commit-body "Record the simulated implementation of $ORPHEUS_TASK_ID." \
      --pr-description "Add a changelog entry for $ORPHEUS_TASK_ID." \
      --technical-explanation "Appended the task ID to CHANGELOG.md without changing earlier entries."
    ;;
  review)
    echo "Simulated review: approving $ORPHEUS_TASK_ID"
    exec orpheus agent review verdict approve
    ;;
  *)
    echo "Unsupported sandbox agent purpose: $ORPHEUS_AGENT_PURPOSE" >&2
    exit 1
    ;;
esac
