package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompileCheck(t *testing.T) {
	for _, prog := range []string{"go", "python3"} {
		if _, err := exec.LookPath(prog); err != nil {
			t.Skip(prog + " is not installed")
		}
	}
	dir := t.TempDir()
	for name, text := range map[string]string{
		"go.mod":         "module x\n\ngo 1.21\n",
		"good/a.go":      "package good\n\nfunc A() int { return 1 }\n",
		"good/a_test.go": "package good\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { panic(\"never run\") }\n",
		"bad/a.go":       "package bad\n\nfunc A() int { return 1 }\n",
		"bad/a_test.go":  "package bad\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { _ = context.Background() }\n",
		"needs/a.go":     "package needs\n\nimport _ \"example.com/not/here\"\n",
		"good.py":        "print('never run')\n",
		"bad.py":         "def f(:\n    pass\n",
		"notes.txt":      "func (",
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env := Env{Root: dir}
	for path, want := range map[string]string{
		"good/a.go": "", "good.py": "", "notes.txt": "", "../outside.go": "", "gone/a.go": "",
		"bad/a_test.go": "undefined: context",
		"bad/a.go":      "undefined: context", // the package, not only the file
		"needs/a.go":    "no required module provides package example.com/not/here",
		"bad.py":        "bad.py line 1: ",
	} {
		got := CompileCheck(context.Background(), env, path)
		if want == "" && got != "" || !strings.Contains(got, want) {
			t.Errorf("%s: got %q, want %q", path, got, want)
		}
	}
	left, _ := filepath.Glob(filepath.Join(dir, "*", "*.test"))
	if len(left) > 0 {
		t.Errorf("left behind %v", left)
	}
}
