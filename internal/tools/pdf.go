package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// pdfTimeout bounds one extraction, so a damaged file cannot hang a turn.
const pdfTimeout = 30 * time.Second

// isPDF reports whether r starts like a PDF. The content decides, not the
// name: a .pdf that is really text still reads as text.
func isPDF(r io.ReaderAt) bool {
	head := make([]byte, 5)
	n, _ := r.ReadAt(head, 0)
	return n == 5 && string(head) == "%PDF-"
}

// pdfPages extracts a PDF's text, one string per page, with poppler's
// pdftotext. Its default mode follows reading order, which keeps the columns of
// a two-column paper apart; -layout would interleave them.
func pdfPages(ctx context.Context, abs string) ([]string, error) {
	bin, err := exec.LookPath("pdftotext")
	if err != nil {
		return nil, errors.New("reading a PDF needs pdftotext, which is not installed; " +
			"tell the user to install poppler (Debian/Ubuntu: sudo apt install poppler-utils)")
	}
	ctx, cancel := context.WithTimeout(ctx, pdfTimeout)
	defer cancel()
	var out, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, "-q", "-enc", "UTF-8", abs, "-")
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("pdftotext did not finish: %w", ctx.Err())
		}
		// -q silences the reason, and exit status 3 is the one worth naming.
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 3 {
			return nil, errors.New("the PDF's permissions do not allow extracting its text")
		}
		return nil, fmt.Errorf("pdftotext could not read this PDF (damaged or password-protected?): %w %s",
			err, strings.TrimSpace(stderr.String()))
	}
	// pdftotext ends every page with a form feed.
	return strings.Split(strings.TrimSuffix(out.String(), "\f"), "\f"), nil
}

// pdfText joins pages under "--- page N ---" markers. first and last (1-based,
// 0 for unset) select pages; the returned line numbers are where that selection
// starts and ends, counted over the whole document, so a line keeps its number
// whichever pages are asked for.
func pdfText(pages []string, first, last int) (text string, from, to int, err error) {
	empty := true
	for _, p := range pages {
		if strings.TrimSpace(p) != "" {
			empty = false
			break
		}
	}
	if empty {
		return "", 0, 0, fmt.Errorf("the PDF has no text in its %d page(s): it is probably scanned images, which need OCR", len(pages))
	}
	if first == 0 {
		first, last = 1, len(pages)
	}
	if first > len(pages) {
		return "", 0, 0, fmt.Errorf("page %d is past the end: the PDF has %d pages", first, len(pages))
	}
	last = min(last, len(pages))
	var b strings.Builder
	line := 1
	for i, p := range pages {
		if i+1 == first {
			from = line
		}
		body := fmt.Sprintf("--- page %d ---\n%s\n", i+1, strings.TrimRight(p, "\n"))
		b.WriteString(body)
		line += strings.Count(body, "\n")
		if i+1 == last {
			to = line - 1
		}
	}
	return b.String(), from, to, nil
}

// parsePages reads "3" or "3-5". Quotes are optional: models send a bare
// number for a single page whatever the schema says.
func parsePages(raw string) (first, last int, err error) {
	s := strings.TrimSpace(strings.Trim(strings.TrimSpace(raw), `"`))
	if s == "" || s == "null" {
		return 0, 0, nil
	}
	a, b, isRange := strings.Cut(s, "-")
	first, err = strconv.Atoi(strings.TrimSpace(a))
	last = first
	if err == nil && isRange {
		last, err = strconv.Atoi(strings.TrimSpace(b))
	}
	if err != nil || first < 1 || last < first {
		return 0, 0, fmt.Errorf(`pages must be like "3" or "3-5", got %q`, s)
	}
	return first, last, nil
}
