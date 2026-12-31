#!/usr/bin/env bash
# Compare what a repository tree gives with the versions a release
# expects (closure-check.sh --expect; tested by
# scripts/release/tests/closure-expect-test.sh).
#
#   scripts/release/closure-expect.sh EXPECTED LATEST RESOLVED
#
# EXPECTED: "<name> <version>-<release> <arch>" per line ("#" comments),
#           the promotion list and the new builds of the release.
# LATEST:   "<name> <version>-<release> <arch>", the newest build of each
#           expected name in the tree (dnf repoquery --latest-limit=1).
# RESOLVED: "<name> <version>-<release> <arch> <repo>", what dnf took
#           for the live and the installed desktop.
# Fails, naming each one, when an expected package is not in the tree,
# when the tree's newest build of it is another version (a line dropped
# from the promotion, or a partial one: the channel would keep serving
# the older build), or when dnf resolved another version of it.
set -euo pipefail
[[ $# -eq 3 ]] || { sed -n '2,18p' "$0"; exit 2; }
awk '
  FILENAME == ARGV[1] {
    if ($0 ~ /^[[:space:]]*(#|$)/) next
    if (NF != 3) { printf "expected list: not \"<name> <version>-<release> <arch>\": %s\n", $0; bad = 1; next }
    k = $1 "." $3
    if ((k in want) && want[k] != $2) { printf "expected list: %s listed as %s and as %s\n", k, want[k], $2; bad = 1 }
    want[k] = $2; order[++n] = k; next
  }
  FILENAME == ARGV[2] { if (NF >= 3) latest[$1 "." $3] = $2; next }
  FILENAME == ARGV[3] {
    if (NF < 4) next
    k = $1 "." $3
    if ((k in want) && want[k] != $2) { printf "resolved %s %s from %s, the release expects %s\n", k, $2, $4, want[k]; bad = 1 }
    next
  }
  END {
    for (i = 1; i <= n; i++) {
      k = order[i]
      if (seen[k]++) continue
      if (!(k in latest)) { printf "%s %s: not in the tree\n", k, want[k]; bad = 1 }
      else if (latest[k] != want[k]) { printf "%s: the newest build in the tree is %s, the release expects %s\n", k, latest[k], want[k]; bad = 1 }
    }
    if (n == 0) { print "expected list: no package"; bad = 1 }
    exit bad
  }' "$1" "$2" "$3"
