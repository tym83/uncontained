package main

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var href = regexp.MustCompile(`href="([^"]+)"`)

// Every link between the pages of the real handbook leads somewhere.
func TestLinks(t *testing.T) {
	pages, err := Build("..")
	if err != nil {
		t.Fatal(err)
	}
	for name, page := range pages {
		if !strings.HasSuffix(name, ".html") {
			continue
		}
		for _, m := range href.FindAllStringSubmatch(string(page), -1) {
			to, id, _ := strings.Cut(m[1], "#")
			if strings.Contains(to, "://") || to == "../lab/" {
				continue
			}
			if plain, err := url.PathUnescape(id); err == nil {
				id = plain // a link to a Russian heading is percent-encoded
			}
			target, ok := pages[to]
			if !ok {
				t.Errorf("%s links to %s, which does not exist", name, m[1])
			} else if id != "" && !strings.Contains(string(target), `id="`+id+`"`) {
				t.Errorf("%s links to %s, and %s has no such heading", name, m[1], to)
			}
		}
	}
}

// repo writes files of a small repository.
func repo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		file := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

const smallBook = `{"title": "B", "repository": "https://example.com/r", "chapters": [
{"slug": "index", "title": "One", "source": "README.md", "sections": ["", "A"]},
{"slug": "two", "title": "Two", "source": "README.md", "sections": ["It's B"]}]}`

func TestSectionsAndLinks(t *testing.T) {
	readme := "# B\n[b](#its-b) [f](docs/x.md)\n## A\n```\n## not a heading\n```\n## It's B\ntext\n"
	root := repo(t, map[string]string{"handbook/book.json": smallBook, "README.md": readme})
	pages, err := Build(root)
	if err != nil {
		t.Fatal(err)
	}
	index := string(pages["index.html"])
	for _, want := range []string{`href="two.html#its-b"`, `href="https://example.com/r/blob/main/docs/x.md"`, "## not a heading"} {
		if !strings.Contains(index, want) {
			t.Errorf("no %s in the page:\n%s", want, index)
		}
	}
	for name, change := range map[string]string{
		"a section in no chapter": readme + "## New\n",
		"a missing section":       strings.Replace(readme, "## A", "## Z", 1),
		"a link to nowhere":       readme + "[x](#nowhere)\n",
	} {
		root := repo(t, map[string]string{"handbook/book.json": smallBook, "README.md": change})
		if _, err := Build(root); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// A chapter is Russian once somebody has written it, not before.
func TestTranslation(t *testing.T) {
	files := map[string]string{
		"handbook/book.json": smallBook, "README.md": "# B\n## A\n## It's B\n",
		"handbook/ru/index.md": "<!-- TODO ru: later -->\n", "handbook/ru/two.md": "# Два\nтекст\n",
	}
	pages, err := Build(repo(t, files))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := pages["index.ru.html"]; ok {
		t.Error("a placeholder became a page")
	}
	if !strings.Contains(string(pages["two.ru.html"]), "Два") || !strings.Contains(string(pages["two.html"]), `href="two.ru.html"`) {
		t.Error("the translated chapter is missing, or nothing links to it")
	}
}
