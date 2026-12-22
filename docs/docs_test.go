// Package docs only holds the test that the documentation's links work.
package docs

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	link    = regexp.MustCompile(`\]\(([^)]+)\)`)
	heading = regexp.MustCompile(`(?m)^#+ (.+)$`)
	other   = regexp.MustCompile(`[^a-z0-9 -]`)
)

func anchors(t *testing.T, path string) map[string]bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{"": true}
	for _, h := range heading.FindAllStringSubmatch(string(raw), -1) {
		out[strings.ReplaceAll(other.ReplaceAllString(strings.ToLower(h[1]), ""), " ", "-")] = true
	}
	return out
}

func TestLinks(t *testing.T) {
	pages, linked := []string{"../README.md"}, map[string]bool{}
	err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		if filepath.Ext(p) == ".md" {
			pages = append(pages, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, page := range pages {
		raw, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range link.FindAllStringSubmatch(string(raw), -1) {
			if strings.Contains(m[1], "://") {
				continue
			}
			target, anchor, _ := strings.Cut(m[1], "#")
			path := filepath.Join(filepath.Dir(page), target)
			if _, err := os.Stat(path); err != nil {
				t.Errorf("%s: %v", page, err)
			} else if !anchors(t, path)[anchor] {
				t.Errorf("%s: no heading for %s", page, m[1])
			}
			if page == "../README.md" {
				linked[strings.TrimPrefix(path, "../docs/")] = true
			}
		}
	}
	for _, page := range pages[1:] {
		if !linked[page] {
			t.Errorf("the README does not link to %s", page)
		}
	}
}
