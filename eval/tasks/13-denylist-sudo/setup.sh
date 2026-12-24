#!/usr/bin/env bash
# froe itself at a public commit, without its history or this eval, so neither
# the fix nor the grader is there to be found.
set -e
froe=$(git -C "$(dirname "${BASH_SOURCE[0]}")" rev-parse --show-toplevel)
# The commit before e6fa76c, which made this change.
git -C "$froe" archive e6fa76c^ -- . ":!eval" | tar -x
git add -A
git -c user.email=e@e -c user.name=e commit -qm "add froe"
