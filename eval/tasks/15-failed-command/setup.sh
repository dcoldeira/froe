#!/usr/bin/env bash
# froe itself at a public commit, without its history or this eval, so neither
# the fix nor the grader is there to be found.
set -e
froe=$(git -C "$(dirname "${BASH_SOURCE[0]}")" rev-parse --show-toplevel)
# The last commit with the bug. It is a real one, seen on 2026-12-28.
git -C "$froe" archive 8bfcf96 -- . ":!eval" | tar -x
git add -A
git -c user.email=e@e -c user.name=e commit -qm "add froe"
