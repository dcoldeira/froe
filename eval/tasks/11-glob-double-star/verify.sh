#!/usr/bin/env bash
# The project's own tests as the run left them, then the hidden ones.
export PATH="$PATH:$HOME/.local/go/bin"
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
go build ./... && go test ./internal/tools/ || exit 1
cp "$here/hidden_test.go.txt" internal/tools/zz_froe_eval_test.go
go test -count=1 -run 'TestFroeEval' ./internal/tools/
