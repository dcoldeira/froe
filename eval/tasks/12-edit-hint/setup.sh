#!/usr/bin/env bash
# froe itself at a public commit, without its history or this eval, so neither
# the fix nor the grader is there to be found.
set -e
froe=$(git -C "$(dirname "${BASH_SOURCE[0]}")" rev-parse --show-toplevel)

git -C "$froe" archive 01e4764^ -- . ":!eval" | tar -x
# Take the behaviour out again: a mismatch of substance got only the generic
# advice, although locateSimilar was already there for whitespace mismatches.
python3 - <<'PY'
p = "internal/tools/edit.go"
s = open(p).read()
i = s.index("\t// Not a whitespace problem, so")
j = s.index('\treturn " - read the file and copy the text exactly')
open(p, "w").write(s[:i] + s[j:])
PY
git add -A
git -c user.email=e@e -c user.name=e commit -qm "add froe"
