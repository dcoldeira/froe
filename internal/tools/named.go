package tools

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// namedPath matches a full path in what a person typed: quoted, or a run of
// characters where a space is backslash-escaped, as a shell or a file manager
// pastes it.
var namedPath = regexp.MustCompile(`"((?:/|~/)[^"\n]+)"|'((?:/|~/)[^'\n]+)'|(?:^|[\s(])((?:/|~/)(?:[^\s\\]|\\.)+)`)

// NamedFiles returns the existing files text names by full path (/… or ~/…),
// symlinks resolved. Pass it only what the USER typed, never model output or
// file contents: what it returns becomes readable outside the project root.
func NamedFiles(text string) []string {
	var found []string
	for _, m := range namedPath.FindAllStringSubmatch(text, -1) {
		p := m[1] + m[2]
		if p == "" {
			p = regexp.MustCompile(`\\(.)`).ReplaceAllString(m[3], "$1")
		}
		if rest, ok := strings.CutPrefix(p, "~/"); ok {
			home, err := os.UserHomeDir()
			if err != nil {
				continue
			}
			p = filepath.Join(home, rest)
		}
		// "…/paper.pdf, please": punctuation is dropped only if the path as
		// typed is not a file.
		for _, c := range []string{p, strings.TrimRight(p, ".,;:!?)")} {
			real, err := filepath.EvalSymlinks(c)
			if err != nil {
				continue
			}
			if info, err := os.Stat(real); err == nil && info.Mode().IsRegular() {
				if !slices.Contains(found, real) {
					found = append(found, real)
				}
				break
			}
		}
	}
	return found
}

// resolveRead is resolve for reading: a file the user named is allowed outside
// the root. Only that file, not its folder, and only to read.
func resolveRead(env Env, path string) (string, error) {
	abs, err := resolve(env, path)
	if err == nil || len(env.Named) == 0 {
		return abs, err
	}
	p := path
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home, herr := os.UserHomeDir(); herr == nil {
			p = filepath.Join(home, rest)
		}
	}
	if real, rerr := filepath.EvalSymlinks(p); rerr == nil && filepath.IsAbs(real) && slices.Contains(env.Named, real) {
		return real, nil
	}
	return "", err
}
