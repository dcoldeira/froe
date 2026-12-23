package tools

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestNamedFiles(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv("HOME", dir)
	plain, spaced := filepath.Join(dir, "paper.pdf"), filepath.Join(dir, "my notes.txt")
	for _, p := range []string{plain, spaced} {
		if err := os.WriteFile(p, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		text string
		want []string
	}{
		{plain + " can you read that", []string{plain}},
		{"read " + plain + ", please", []string{plain}},
		{"read (" + plain + ")", []string{plain}},
		{"read ~/paper.pdf", []string{plain}},
		{"read " + dir + `/my\ notes.txt`, []string{spaced}},
		{`read "` + spaced + `" now`, []string{spaced}},
		{plain + " and " + plain, []string{plain}},
		{"read paper.pdf", nil}, // relative: the root's own rules apply
		{"look in " + dir, nil}, // a folder is never granted
		{"read " + dir + "/missing.pdf", nil},
		{"src" + plain, nil}, // the middle of a longer path
	}
	for _, c := range cases {
		if got := NamedFiles(c.text); !slices.Equal(got, c.want) {
			t.Errorf("%q: got %v, want %v", c.text, got, c.want)
		}
	}
}

// Naming a file opens that file for reading and nothing else: not a neighbour,
// not writing, not editing.
func TestNamedFileIsReadOnlyAndExact(t *testing.T) {
	env := sandbox(t)
	out, _ := filepath.EvalSymlinks(t.TempDir())
	named, other := filepath.Join(out, "named.txt"), filepath.Join(out, "other.txt")
	for _, p := range []string{named, other} {
		if err := os.WriteFile(p, []byte("hello\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := run(t, Read{}, env, map[string]any{"path": named}); !errors.Is(err, ErrOutsideRoot) {
		t.Fatalf("before it is named: %v", err)
	}
	env.Named = NamedFiles("read " + named)
	if got, err := run(t, Read{}, env, map[string]any{"path": named}); err != nil || got != "     1|hello\n" {
		t.Errorf("named file: %q, %v", got, err)
	}
	if _, err := run(t, Read{}, env, map[string]any{"path": other}); !errors.Is(err, ErrOutsideRoot) {
		t.Errorf("a neighbour was readable: %v", err)
	}
	if _, err := run(t, Write{}, env, map[string]any{"path": named, "content": "x"}); !errors.Is(err, ErrOutsideRoot) {
		t.Errorf("write: %v", err)
	}
	if _, err := run(t, Edit{}, env, map[string]any{"path": named, "old_string": "hello", "new_string": "x"}); !errors.Is(err, ErrOutsideRoot) {
		t.Errorf("edit: %v", err)
	}
}
