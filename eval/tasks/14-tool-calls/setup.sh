#!/usr/bin/env bash
# froe itself at a public commit, without its history or this eval, so neither
# the fix nor the grader is there to be found.
set -e
froe=$(git -C "$(dirname "${BASH_SOURCE[0]}")" rev-parse --show-toplevel)
# The commit before 1b47720, which made this change.
git -C "$froe" archive 1b47720^ -- . ":!eval" | tar -x
git add -A
git -c user.email=e@e -c user.name=e commit -qm "add froe"
