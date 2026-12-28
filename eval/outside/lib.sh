# Shared by run.sh and selftest.sh.
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cache="${OUTSIDE_CACHE:-${XDG_CACHE_HOME:-$HOME/.cache}/froe-eval-outside}"

# fetch puts a task's project in the cache, before and after the fix, with what
# its tests need. Only this step uses the network.
fetch() {
  local repo fix kind; . "$1/source"
  local dir="$cache/${repo//\//-}-${fix:0:9}"
  if [ ! -d "$dir/after" ]; then
    rm -rf "$dir"; mkdir -p "$dir/git"
    ( cd "$dir/git" && git init -q && git fetch -q --depth 2 "https://github.com/$repo" "$fix" ) || return 1
    mkdir "$dir/before" "$dir/after.tmp"
    git -C "$dir/git" archive "$fix^" | tar -x -C "$dir/before" &&
      git -C "$dir/git" archive "$fix" | tar -x -C "$dir/after.tmp" || return 1
    [ -f "$dir/before/go.mod" ] && ( cd "$dir/before" && go mod download )
    mv "$dir/after.tmp" "$dir/after"
  fi
  if [ ! -x "$cache/venv/bin/pytest" ]; then
    python3 -m venv "$cache/venv" && "$cache/venv/bin/pip" -q install pytest pytest-cov six freezegun hypothesis typing_extensions
  fi
  echo "$dir"
}

# grade runs a task's verify.sh in the current directory. $1 task, $2 project in
# the cache, $3 the agent's final output.
grade() {
  UPSTREAM="$2/after" OUT="$3" PATH="$cache/venv/bin:$PATH" bash -c '
    failed=0
    # answer KEY VALUE: the last "KEY: ..." line must give exactly VALUE. Case,
    # quotes, bold, a call'"'"'s brackets, a type before the name and a directory do not matter.
    answer() {
      got=$(tr -d "\`*\"" < "$OUT" | grep -iE "^[[:space:]>-]*$1:" | tail -1 | sed -E "s/^[^:]*:[[:space:]]*//; s/[[:space:].]*$//; s/\(\)$//")
      got=${got##*/}; got=${got##*.}; want=${2##*.}
      [ "${got,,}" = "${want,,}" ] || { echo "$1: got \"$got\", want \"$2\""; failed=1; }
    }
    . "$1"; rc=$?; [ "$failed" = 0 ] && [ "$rc" = 0 ]' _ "$1/verify.sh"
}
