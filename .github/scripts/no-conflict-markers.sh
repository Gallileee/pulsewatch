#!/usr/bin/env bash
# Fails if a tracked text file still has merge conflict markers (<<<<<<<, |||||||, =======,
# >>>>>>> at the start of a line). Merging main into a branch once left them in README.md,
# and nothing else checks Markdown or YAML for them.
#   bash .github/scripts/no-conflict-markers.sh
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
if git grep -nIE '^(<{7}|\|{7}|>{7})( |$)|^={7}$' -- ':!*.png'; then
  echo "merge conflict markers found (above): resolve them" >&2
  exit 1
fi
echo "no merge conflict markers"
