#!/usr/bin/env bash
# check-lite-pin.sh — fail if any place that states the built Lite UI
# pin disagrees with PINNED_COMMIT in scripts/rebuild-lite-ui.sh
# (the source of truth; lite-ci verifies dist/ against that pin).
# Historical oracle comments (e.g. Gowa-Lite @ 0814ff8 in ported
# service code) are provenance, not the built pin, and are not checked.
#
# Usage: scripts/check-lite-pin.sh [REPO_ROOT]
set -euo pipefail

ROOT="${1:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}"
PIN="$(sed -n 's/^PINNED_COMMIT="\([0-9a-f]*\)"$/\1/p' "$ROOT/scripts/rebuild-lite-ui.sh")"
SHORT="$(sed -n 's/^PINNED_SHORT="\([0-9a-f]*\)"$/\1/p' "$ROOT/scripts/rebuild-lite-ui.sh")"

fail=0
check() { # file, exact string that must appear
  if ! grep -qF "$2" "$ROOT/$1"; then
    echo "check-lite-pin: $1 does not state the built pin; expected: $2" >&2
    fail=1
  fi
}

[ -n "$PIN" ] && [ -n "$SHORT" ] || { echo "check-lite-pin: no PINNED_COMMIT/PINNED_SHORT in scripts/rebuild-lite-ui.sh" >&2; exit 1; }
case "$PIN" in "$SHORT"*) ;; *) echo "check-lite-pin: PINNED_SHORT $SHORT is not a prefix of PINNED_COMMIT $PIN" >&2; exit 1 ;; esac

check .github/workflows/lite-ci.yml "ref: $PIN"
check NOTICE.md "commit \`$PIN\`"
check readme.md "(currently \`$SHORT\`)"
check src/internal/lite/ui/embed.go "Lite@$SHORT"
check src/internal/lite/ui/inventory.md "Gowa-Lite @ \`$SHORT\` (\`$PIN\`)"

[ "$fail" -eq 0 ] || { echo "check-lite-pin: pin drift — update every spot above to Lite@$SHORT ($PIN), or bump PINNED_COMMIT and re-vendor." >&2; exit 1; }
echo "check-lite-pin: OK — all built-pin spots agree on Lite@$SHORT ($PIN)."
