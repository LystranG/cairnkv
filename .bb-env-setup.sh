#!/usr/bin/env bash
set -euo pipefail

# Ensure Go and local dev tools are discoverable when BB's host daemon runs with a minimal PATH.
for dir in \
  "$HOME/.local/share/mise/shims" \
  "$HOME/.local/bin" \
  "$HOME/go/bin" \
  "/opt/homebrew/bin" \
  "/usr/local/bin"; do
  if [ -d "$dir" ] && [[ ":$PATH:" != *":$dir:"* ]]; then
    PATH="$dir:$PATH"
  fi
done
export PATH

if ! command -v go >/dev/null 2>&1; then
  echo "Error: go was not found on PATH. Install Go (matching go.mod) or expose it to the BB host daemon PATH." >&2
  exit 1
fi

go mod download

# Point copied graphify metadata at this worktree instead of the source checkout.
if [ -d "graphify-out" ]; then
  pwd > graphify-out/.graphify_root
fi

if ! command -v just >/dev/null 2>&1; then
  echo "Warning: just was not found on PATH; 'just ci' will be unavailable until installed." >&2
fi
