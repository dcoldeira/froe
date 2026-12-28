#!/usr/bin/env bash
# Checks the graders: each must reject the project as it was and accept the
# real fix, or reject a wrong answer and accept the right one. No model runs.
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
bad=0
for task in "$here"/tasks/*/; do
  task=${task%/}; name=$(basename "$task"); . "$task/source"
  dir=$(fetch "$task") || { echo "$name: could not fetch"; bad=1; continue; }
  w=$(mktemp -d)
  if [ "$kind" = fix ]; then
    cp -r "$dir/before" "$w/no"; cp -r "$dir/after" "$w/yes"
  else
    mkdir "$w/no" "$w/yes"
    grep -oE '^answer .*' "$task/verify.sh" | tr ';' '\n' | sed -E 's/^ *answer //' | while read -r l; do eval "set -- $l"; echo "**$1**: \`$2\`"; done > "$w/right"
    sed '1s/: .*/: wrong/' "$w/right" > "$w/wrong"
  fi
  ( cd "$w/no" && grade "$task" "$dir" "$w/wrong" ) > "$w/no.log" 2>&1 && { echo "$name: ACCEPTS the unfixed code or a wrong answer"; bad=1; }
  ( cd "$w/yes" && grade "$task" "$dir" "$w/right" ) > "$w/yes.log" 2>&1 || { echo "$name: REJECTS the right one"; tail -5 "$w/yes.log"; bad=1; }
  grep -hE '^(FAILED|--- FAIL|.*got ")' "$w/no.log" | head -3 | sed "s/^/  $name, unfixed: /"
  rm -rf "$w"
done
[ $bad = 0 ] && echo "all graders ok"
exit $bad
