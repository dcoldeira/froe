#!/usr/bin/env bash
# froe itself at a public commit, without its history or this eval, so neither
# the fix nor the grader is there to be found.
set -e
froe=$(git -C "$(dirname "${BASH_SOURCE[0]}")" rev-parse --show-toplevel)

git -C "$froe" archive 583508e -- . ":!eval" | tar -x
# Put the bug back: only the first ** was expanded, and filepath.Match reads
# the next one as a single-segment *.
python3 - <<'PY'
import re
p = "internal/tools/glob.go"
s = open(p).read()
new = re.sub(r"\t+// Recurse, not filepath.Match.*?\n.*?\n(\t+)if matchGlob\(suffix, rest\) \{",
             r"\1if ok, _ := filepath.Match(suffix, rest); ok {", s, flags=re.S)
assert new != s
open(p, "w").write(new)
# The project's test for it goes too, or the task starts with a failing test.
p = "internal/tools/tools_test.go"
s = open(p).read()
new = re.sub(r'.*"src/\*\*/sensing/\*\*/\*\.py".*\n', "", s)
assert new != s
open(p, "w").write(new)
PY
git add -A
git -c user.email=e@e -c user.name=e commit -qm "add froe"
