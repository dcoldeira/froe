package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// pdfSandbox is a project with doc.pdf and, first on PATH, a stand-in
// pdftotext that runs script, so these tests need no poppler.
func pdfSandbox(t *testing.T, script string) Env {
	t.Helper()
	env := sandbox(t)
	if err := os.WriteFile(filepath.Join(env.Root, "doc.pdf"), []byte("%PDF-1.4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "pdftotext"), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	return env
}

const threePages = `printf 'alpha\nbeta\n\fgamma\n\fdelta\n\f'`

func TestReadPDFMarksPages(t *testing.T) {
	env := pdfSandbox(t, threePages)
	out, err := run(t, Read{}, env, map[string]any{"path": "doc.pdf"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"PDF, 3 pages", "     1|--- page 1 ---\n     2|alpha\n", "     4|--- page 2 ---\n     5|gamma\n", "     7|delta\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// A line keeps its number whichever pages are asked for, and a bare number
// works for a single page.
func TestReadPDFPageRange(t *testing.T) {
	env := pdfSandbox(t, threePages)
	for _, pages := range []any{"2", 2, "2-2"} {
		out, err := run(t, Read{}, env, map[string]any{"path": "doc.pdf", "pages": pages})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(out, "\n     4|--- page 2 ---\n     5|gamma\n") {
			t.Errorf("pages %v: %q", pages, out)
		}
	}
	out, err := run(t, Read{}, env, map[string]any{"path": "doc.pdf", "pages": "2-9"})
	if err != nil || !strings.Contains(out, "delta") || strings.Contains(out, "alpha") {
		t.Errorf("a range past the end should stop at the last page: %v %q", err, out)
	}
}

func TestReadPDFErrorsSayWhatToDo(t *testing.T) {
	cases := []struct {
		name, script string
		pages        string
		want         string
	}{
		{"past the end", threePages, "7", "has 3 pages"},
		{"backwards range", threePages, "3-1", "pages must be like"},
		{"scanned", `printf '\f\f'`, "", "OCR"},
		{"damaged", "exit 1", "", "password-protected"},
		{"copying forbidden", "exit 3", "", "permissions"},
	}
	for _, c := range cases {
		env := pdfSandbox(t, c.script)
		_, err := run(t, Read{}, env, map[string]any{"path": "doc.pdf", "pages": c.pages})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		}
	}
	env := pdfSandbox(t, threePages)
	t.Setenv("PATH", t.TempDir())
	if _, err := run(t, Read{}, env, map[string]any{"path": "doc.pdf"}); err == nil || !strings.Contains(err.Error(), "poppler-utils") {
		t.Errorf("no pdftotext: got %v, want an install hint", err)
	}
}

// The content decides: text named .pdf is read as text.
func TestReadTextNamedPDF(t *testing.T) {
	env := pdfSandbox(t, "exit 1")
	if err := os.WriteFile(filepath.Join(env.Root, "notes.pdf"), []byte("plain\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := run(t, Read{}, env, map[string]any{"path": "notes.pdf"})
	if err != nil || out != "     1|plain\n" {
		t.Errorf("got %q, %v", out, err)
	}
}

func TestReadPDFWithPoppler(t *testing.T) {
	if _, err := exec.LookPath("pdftotext"); err != nil {
		t.Skip("pdftotext not installed")
	}
	env := sandbox(t)
	// No xref table: poppler rebuilds it.
	pdf := "%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n" +
		"2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj\n" +
		"3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 300 100]/Contents 4 0 R/Resources<</Font<</F1 5 0 R>>>>>>endobj\n" +
		"4 0 obj<</Length 41>>stream\nBT /F1 18 Tf 20 40 Td (Hello froe) Tj ET \nendstream endobj\n" +
		"5 0 obj<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>endobj\ntrailer<</Root 1 0 R>>\n%%EOF\n"
	if err := os.WriteFile(filepath.Join(env.Root, "real.pdf"), []byte(pdf), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := run(t, Read{}, env, map[string]any{"path": "real.pdf"})
	if err != nil || !strings.Contains(out, "Hello froe") {
		t.Errorf("got %q, %v", out, err)
	}
}
