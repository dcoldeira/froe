package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// compileTimeout bounds the check after an edit. A project too big to compile
// in this time goes without: the model still has bash.
const compileTimeout = 20 * time.Second

const maxCompileErrors = 6

var goError = regexp.MustCompile(`^\S+\.go:\d+(:\d+)?: `)

// CompileCheck compiles what an edited file belongs to and returns the errors,
// or "" when there are none or it cannot tell. It runs nothing from the
// project and writes nothing to it.
//
// Go: the package with its tests, compiled and thrown away. Python: a syntax
// check. GOPROXY=off keeps it from downloading what a new import would need.
func CompileCheck(ctx context.Context, env Env, path string) string {
	abs, err := resolve(env, path)
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, compileTimeout)
	defer cancel()

	switch filepath.Ext(abs) {
	case ".go":
		cmd := exec.CommandContext(ctx, "go", "test", "-c", "-vet=off", "-o", os.DevNull, ".")
		cmd.Dir = filepath.Dir(abs)
		cmd.Env = append(os.Environ(), "GOPROXY=off")
		out, err := cmd.CombinedOutput()
		if err == nil || ctx.Err() != nil {
			return ""
		}
		var errs []string
		for _, line := range strings.Split(string(out), "\n") {
			if goError.MatchString(line) && !strings.Contains(line, "GOPROXY") {
				errs = append(errs, line)
			}
		}
		if len(errs) > maxCompileErrors {
			errs = append(errs[:maxCompileErrors], "...")
		}
		return strings.Join(errs, "\n")
	case ".py":
		cmd := exec.CommandContext(ctx, "python3", "-I", "-c",
			"import ast, sys\n"+
				"try: ast.parse(open(sys.argv[1], 'rb').read())\n"+
				"except SyntaxError as e: print(f'line {e.lineno}: {e.msg}')\n"+
				"except Exception: pass", abs)
		out, err := cmd.Output()
		if err != nil || len(out) == 0 {
			return ""
		}
		return filepath.Base(abs) + " " + strings.TrimSpace(string(out))
	}
	return ""
}
