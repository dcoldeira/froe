cp "$UPSTREAM/interp/handler_test.go" interp/ && go test -count=1 -run 'Handler|Env|Vars' ./interp
