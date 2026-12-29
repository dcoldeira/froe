#!/usr/bin/env bash
# froe against other agents, on projects neither was tuned on.
#
#   bash eval/outside/run.sh                     # froe and opencode, 3 runs each
#   AGENTS=froe REPEATS=1 ONLY=04-count-flag bash eval/outside/run.sh
#
# Every run is offline: the agent sits in its own network namespace where the
# only thing it can reach is the local model. That is the case froe is for, and
# it keeps an agent from looking up the fix. It cannot see this directory or
# the cached fix either. Needs Linux and bubblewrap (bwrap).
set -u
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
AGENTS="${AGENTS:-froe opencode}"
REPEATS="${REPEATS:-3}"
ONLY="${ONLY:-}"
TIMEOUT="${TIMEOUT:-600}"                    # stop a run here
BAR="${BAR:-300}"                            # and count how many passed within this
FROE="$(command -v "${FROE:-froe}")"; [ -x "$FROE" ] || { echo "no froe to run"; exit 1; }
OPENCODE="$(readlink -f "$(command -v opencode || echo /none)")"
EFFORT="${EFFORT:-}"                       # froe only; empty is froe's default
PORT="${PORT:-8080}"                       # where llama-server listens
WORK="$(mktemp -d)"
results="$WORK/results.tsv"
gocache="$cache/gocache"; mkdir -p "$gocache"

curl -sf -m 5 "http://127.0.0.1:$PORT/health" >/dev/null || { echo "no model on port $PORT - start it first (froe ask hi)"; exit 1; }
command -v bwrap >/dev/null || { echo "bubblewrap is not installed"; exit 1; }

# The model's port, carried over the namespace boundary by a unix socket.
cat > "$WORK/pipe.py" <<'PY'
import socket, sys, threading
def dial(a):
    s = socket.socket(socket.AF_UNIX if "/" in a else socket.AF_INET)
    s.connect(a if "/" in a else ("127.0.0.1", int(a)))
    return s
def copy(a, b):
    try:
        while d := a.recv(65536): b.sendall(d)
    except OSError: pass
    for s in (a, b):
        try: s.shutdown(socket.SHUT_RDWR)
        except OSError: pass
src, dst = sys.argv[1:]
l = socket.socket(socket.AF_UNIX if "/" in src else socket.AF_INET)
l.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
l.bind(src if "/" in src else ("127.0.0.1", int(src))); l.listen(16)
while True:
    c, _ = l.accept()
    try: d = dial(dst)
    except OSError: c.close(); continue
    for p in ((c, d), (d, c)): threading.Thread(target=copy, args=p, daemon=True).start()
PY
python3 "$WORK/pipe.py" "$WORK/model.sock" "$PORT" & pipe=$!
trap 'kill $pipe 2>/dev/null' EXIT

# PYTHONPATH makes the project win over an installed copy: freezegun brings its
# own, fixed dateutil, and on 2026-12-29 both agents tested that instead and
# found no bug.
#
# offline DIR HOME CMD... runs CMD in DIR with no network but the model.
offline() {
  local dir=$1 home=$2; shift 2
  bwrap --die-with-parent --unshare-net --unshare-pid --ro-bind / / --dev /dev --proc /proc --tmpfs /tmp \
    --tmpfs "$cache" --ro-bind "$cache/venv" "$cache/venv" --bind "$gocache" "$gocache" --tmpfs "$(dirname "$here")" \
    --ro-bind "$WORK/pipe.py" /tmp/pipe.py --bind "$WORK/model.sock" /tmp/model.sock --ro-bind "$FROE" /tmp/froe \
    --bind "$home" /tmp/home --bind "$dir" /tmp/project --chdir /tmp/project --clearenv \
    --setenv HOME /tmp/home --setenv PATH "$cache/venv/bin:$PATH" --setenv LANG C.UTF-8 --setenv TERM dumb \
    --setenv FROE_CONFIG_DIR /tmp/home/froe --setenv PYTHONDONTWRITEBYTECODE 1 --setenv PYTHONPATH /tmp/project/src:/tmp/project \
    --setenv GOMODCACHE "$(go env GOMODCACHE)" --setenv GOCACHE "$gocache" --setenv GOPROXY off --setenv GOFLAGS -mod=mod \
    bash -c 'python3 /tmp/pipe.py '"$PORT"' /tmp/model.sock & sleep 0.3; "$@"' _ "$@"
}

printf 'agent\ttask\tresult\tsecs\tlines changed\twhy\n' > "$results"
for run in $(seq "$REPEATS"); do for task in "$here"/tasks/*/; do
  task=${task%/}; name=$(basename "$task"); [ -n "$ONLY" ] && [ "$ONLY" != "$name" ] && continue
  . "$task/source"; dir=$(fetch "$task") || { echo "$name: could not fetch"; continue; }
  for agent in $AGENTS; do
    w="$WORK/$name/$agent-$run"; mkdir -p "$w/home"
    # A question is asked about the fixed code; a fix starts from the broken one.
    base=before; [ "$kind" = explain ] && base=after
    cp -r "$dir/$base" "$w/project"
    git -C "$w/project" init -q; git -C "$w/project" add -A -f; git -C "$w/project" -c user.email=e@e -c user.name=e commit -qm "initial commit"
    case $agent in
      froe) cmd=(/tmp/froe do -yolo ${EFFORT:+-effort "$EFFORT"}) ;;
      opencode)
        mkdir -p "$w/home/.config/opencode"; cp "${OPENCODE_CONFIG_FILE:-$HOME/.config/opencode/opencode.json}" "$w/home/.config/opencode/opencode.json"
        cmd=("$OPENCODE" run --standalone --auto -m "${OPENCODE_MODEL:-llamacpp/qwen4-35b-a3b}") ;;
      *) echo "unknown agent $agent"; exit 1 ;;
    esac
    start=$(date +%s)
    offline "$w/project" "$w/home" timeout "$TIMEOUT" "${cmd[@]}" "$(cat "$task/prompt.txt")" > "$w/answer.txt" 2> "$w/progress.txt" < /dev/null; rc=$?
    secs=$(( $(date +%s) - start ))
    # What a developer would have to read: changed lines outside the tests.
    git -C "$w/project" add -A
    lines=$(git -C "$w/project" diff --cached --numstat -- . ':!*_test.go' ':!tests' ':!test*' | awk '{n+=$1+$2} END{print n+0}')
    git -C "$w/project" diff --cached > "$w/change.diff"
    result=FAIL; why=""
    if [ $rc = 126 ] || [ $rc = 127 ]; then
      echo "$agent did not start: $(tail -1 "$w/progress.txt")"; exit 1   # the setup's fault, not a result
    elif [ $rc = 124 ]; then why="timeout"
    elif [ "$kind" = explain ] && [ -s "$w/change.diff" ]; then why="changed files when told not to"
    elif ( cd "$w/project" && grade "$task" "$dir" "$w/answer.txt" ) > "$w/grade.txt" 2>&1; then result=PASS
    else why=$(grep -m1 -E 'got "|^FAILED|--- FAIL|rror' "$w/grade.txt" | tr '\t' ' ' | cut -c1-70); fi
    printf '%s\t%s\t%s\t%s\t%s\t%s\n' "$agent" "$name" "$result" "$secs" "$lines" "$why" | tee -a "$results"
  done
done; done

echo
awk -v bar="$BAR" -F'\t' 'NR>1 {n[$1]++; p[$1]+=($3=="PASS"); q[$1]+=($3=="PASS" && $4<=bar); s[$1]+=$4; if ($3=="PASS" && $5>0) {l[$1]+=$5; f[$1]++}}
  END {for (a in n) printf "%-10s %d/%d passed, %d of them within %d s, %d s a run on average, %.1f lines changed per passing fix\n", a, p[a], n[a], q[a], bar, s[a]/n[a], (f[a] ? l[a]/f[a] : 0)}' "$results"
echo "artefacts: $WORK"
