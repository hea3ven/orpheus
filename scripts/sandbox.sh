#!/usr/bin/env bash
set -euo pipefail

CDPATH= cd "$(dirname "$0")/.."
root="$(pwd -P)/.sandbox"
repo="$root/sample"
cli="$root/orpheus"

seed() {
  # Ignore the caller's repository, identity, templates and hooks.
  unset "${!GIT_@}"
  export HOME="$root/home" XDG_CONFIG_HOME="$root/config" GIT_CONFIG_NOSYSTEM=1
  git init -q --bare -b main "$root/origin.git"
  git init -q -b main "$repo"
  git -C "$repo" config user.name "Orpheus Sandbox"
  git -C "$repo" config user.email sandbox@example.invalid

  printf '# Field notes\n\nA collection of observations from the trail.\n' > "$repo/README.md"
  printf '# Observations\n\n- A heron at the river bend.\n' > "$repo/notes.md"
  printf '# Changelog\n' > "$repo/CHANGELOG.md"
  git -C "$repo" add README.md notes.md CHANGELOG.md
  git -C "$repo" commit -qm "Start the field notebook"
  git -C "$repo" remote add origin "$root/origin.git"
  git -C "$repo" push -qu origin main
  git -C "$repo" remote set-head origin main

  mkdir -p "$root/config/orpheus"
  install -m 600 scripts/sandbox-config.yaml "$root/config/orpheus/config.yaml"
  install -m 600 scripts/scenarios/default.yaml "$root/scenario.yaml"
  "$cli" repo add "$repo" --task-source gig --prefix demo
  "$cli" repo config set sample integration-flow direct-merge
  "$cli" task create --repo sample --title "Link the observations" \
    --description "Help readers find the field notes from the README." \
    --acceptance "README.md links to notes.md."
  "$cli" task create --repo sample --title "Record a second sighting" \
    --description "Add an observation from the forest trail to notes.md." \
    --acceptance "Both the river and forest observations are listed."
  "$cli" task create --repo sample --title "Document the first entry" \
    --description "Summarize the notebook's first entry in CHANGELOG.md." \
    --acceptance "The changelog mentions the heron sighting."
}

if [[ -L "$root" || ( -e "$root" && ! -f "$root/.orpheus-sandbox" ) ]]; then
  echo "Refusing to modify an unmanaged .sandbox: $root" >&2
  exit 1
fi

case "$1" in
  sandbox-clean) rm -rf "$root"; exit 0 ;;
  sandbox-reset) rm -rf "$root" ;;
  sandbox) ;;
  *) exit 2 ;;
esac

if [[ ! -d "$root" ]]; then
  mkdir -m 700 "$root"
  touch "$root/.orpheus-sandbox"
  mkdir "$root/bin" "$root/home"
elif [[ ! -f "$root/.ready" ]]; then
  echo "Incomplete sandbox initialization. Run 'make sandbox-reset' to start over." >&2
  exit 1
fi

go build -buildvcs=false -o "$root/bin/orpheus" ./cmd/orpheus
install -m 755 scripts/sandbox-orpheus.sh "$cli"
go build -buildvcs=false -o "$root/bin/sandbox-agent" ./scripts/sandbox-agent

if [[ ! -f "$root/.ready" ]]; then
  seed </dev/null
  touch "$root/.ready"
fi
echo "Ready: .sandbox/orpheus task list"
