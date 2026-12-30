package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
)

//go:embed page.html
var pageHTML string

//go:embed style.css
var styleCSS []byte

var page = template.Must(template.New("page").Parse(pageHTML))

// Book says which parts of which files make which chapter: book.json.
type Book struct {
	Title      string    `json:"title"`
	Repository string    `json:"repository"`
	Chapters   []Chapter `json:"chapters"`
	// LeftOut are sections, as "file#Section", that are in no chapter.
	LeftOut []string `json:"leftOut"`
}

// Chapter is one page. Without sections it is the whole file; the section ""
// is everything before the first one.
type Chapter struct {
	Slug     string   `json:"slug"`
	Title    string   `json:"title"`
	Source   string   `json:"source"`
	Sections []string `json:"sections"`

	text string
}

// file is the name of the page in a language.
func (c Chapter) file(lang string) string {
	if lang == english {
		return c.Slug + ".html"
	}
	return c.Slug + "." + lang + ".html"
}

const (
	english = "en"
	russian = "ru"
)

// Build makes all the pages, by file name.
func Build(root string) (map[string][]byte, error) {
	b, err := os.ReadFile(filepath.Join(root, "handbook", "book.json"))
	if err != nil {
		return nil, fmt.Errorf("cannot read the book: %w", err)
	}
	var book Book
	if err := json.Unmarshal(b, &book); err != nil {
		return nil, fmt.Errorf("cannot parse book.json: %w", err)
	}
	if err := book.read(root); err != nil {
		return nil, err
	}
	translated, err := book.translation(root)
	if err != nil {
		return nil, err
	}
	pages := map[string][]byte{"style.css": styleCSS}
	if err := book.render(english, book.Chapters, translated, pages); err != nil {
		return nil, err
	}
	return pages, book.render(russian, translated, book.Chapters, pages)
}

// read fills in the text of the chapters, and fails when a section of a file
// is missing or is in no chapter.
func (b *Book) read(root string) error {
	unused := map[string]bool{}
	files := map[string]string{}
	for _, c := range b.Chapters {
		text, err := os.ReadFile(filepath.Join(root, c.Source))
		if err != nil {
			return fmt.Errorf("cannot read a source: %w", err)
		}
		files[c.Source] = string(text)
		for name := range sections(string(text)) {
			unused[c.Source+"#"+name] = true
		}
	}
	for i, c := range b.Chapters {
		parts := sections(files[c.Source])
		if len(c.Sections) == 0 {
			b.Chapters[i].text = files[c.Source]
			for name := range parts {
				delete(unused, c.Source+"#"+name)
			}
		}
		for _, name := range c.Sections {
			if parts[name] == "" {
				return fmt.Errorf("%s has no section %q", c.Source, name)
			}
			b.Chapters[i].text += parts[name] + "\n"
			delete(unused, c.Source+"#"+name)
		}
	}
	for _, key := range b.LeftOut {
		delete(unused, key)
	}
	for key := range unused {
		return fmt.Errorf("the section %s is in no chapter of book.json", key)
	}
	return nil
}

// sections splits a file at its second-level headings.
func sections(file string) map[string]string {
	out := map[string]string{}
	name, fenced := "", false
	for line := range strings.Lines(file) {
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
		}
		if title, ok := strings.CutPrefix(line, "## "); ok && !fenced {
			name = strings.TrimSpace(title)
		}
		out[name] += line
	}
	return out
}

var comment = regexp.MustCompile(`(?s)<!--.*?-->`)

// translation is the chapters that have been translated: those whose file in
// handbook/ru, or .ru.md next to the source, has more in it than a comment.
func (b *Book) translation(root string) ([]Chapter, error) {
	var done []Chapter
	for _, c := range b.Chapters {
		source := filepath.Join("handbook", russian, c.Slug+".md")
		if len(c.Sections) == 0 { // a whole file may have its translation next to it
			if beside := strings.TrimSuffix(c.Source, ".md") + ".ru.md"; exists(filepath.Join(root, beside)) {
				source = beside
			}
		}
		text, err := os.ReadFile(filepath.Join(root, source))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("cannot read a translation: %w", err)
		}
		c.text = strings.TrimSpace(comment.ReplaceAllString(string(text), ""))
		if c.text == "" {
			continue
		}
		if title, rest, ok := strings.Cut(c.text, "\n"); ok && strings.HasPrefix(title, "# ") {
			c.Title, c.text = strings.TrimPrefix(title, "# "), rest
		}
		done = append(done, c)
	}
	return done, nil
}

func exists(file string) bool {
	_, err := os.Stat(file)
	return err == nil
}

type link struct{ Href, Text string }

func (b *Book) render(lang string, chapters, other []Chapter, pages map[string][]byte) error {
	md := goldmark.New(goldmark.WithExtensions(extension.Table), goldmark.WithParserOptions(parser.WithAutoHeadingID()),
		goldmark.WithRendererOptions(html.WithXHTML()))
	anchors := map[string]string{} // file#id: the page it is on
	for _, c := range chapters {
		for _, id := range headings(md, c.text) {
			anchors[c.Source+"#"+id] = c.file(lang)
		}
	}
	for i, c := range chapters {
		source := []byte(c.text)
		doc := md.Parser().Parse(text.NewReader(source), parser.WithContext(parser.NewContext(parser.WithIDs(&ids{}))))
		if err := b.relink(doc, c, lang, chapters, anchors); err != nil {
			return err
		}
		var body bytes.Buffer
		if err := md.Renderer().Render(&body, source, doc); err != nil {
			return fmt.Errorf("cannot render %s: %w", c.Slug, err)
		}
		view := map[string]any{
			"Lang": lang, "Book": b.Title, "Repository": b.Repository, "Title": c.Title, "Current": c.file(lang),
			"Body": template.HTML(body.String()), //nolint:gosec // made from the repository's own files, raw HTML left out
		}
		var contents []link
		for _, x := range chapters {
			contents = append(contents, link{x.file(lang), x.Title})
		}
		view["Chapters"] = contents
		if i+1 < len(chapters) {
			view["Next"] = contents[i+1]
		}
		for _, x := range other {
			if x.Slug == c.Slug {
				view["Other"] = map[string]link{english: {x.file(russian), "Русский"}, russian: {x.file(english), "English"}}[lang]
			}
		}
		var out bytes.Buffer
		if err := page.Execute(&out, view); err != nil {
			return fmt.Errorf("cannot fill in %s: %w", c.Slug, err)
		}
		pages[c.file(lang)] = out.Bytes()
	}
	return nil
}

func headings(md goldmark.Markdown, source string) []string {
	var found []string
	doc := md.Parser().Parse(text.NewReader([]byte(source)), parser.WithContext(parser.NewContext(parser.WithIDs(&ids{}))))
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if id, ok := n.AttributeString("id"); ok && entering {
			if b, isBytes := id.([]byte); isBytes {
				found = append(found, string(b))
			}
		}
		return ast.WalkContinue, nil
	})
	return found
}

// relink turns the links between files of the repository into links between
// pages, and into links to GitHub where no chapter has the file.
func (b *Book) relink(doc ast.Node, c Chapter, lang string, chapters []Chapter, anchors map[string]string) error {
	err := ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		l, ok := n.(*ast.Link)
		if !ok || !entering {
			return ast.WalkContinue, nil
		}
		to, err := b.target(string(l.Destination), c, lang, chapters, anchors)
		if err != nil {
			return ast.WalkStop, err
		}
		l.Destination = []byte(to)
		return ast.WalkContinue, nil
	})
	if err != nil {
		return fmt.Errorf("a broken link: %w", err)
	}
	return nil
}

// target is where a link of a chapter leads in the handbook.
func (b *Book) target(to string, c Chapter, lang string, chapters []Chapter, anchors map[string]string) (string, error) {
	if strings.Contains(to, "://") || strings.HasPrefix(to, "mailto:") {
		return to, nil
	}
	file, id, _ := strings.Cut(to, "#")
	here := file == ""
	if here {
		file = c.Source
	} else {
		file = path.Join(path.Dir(c.Source), file)
	}
	if lang != english && strings.HasSuffix(file, "."+lang+".md") {
		file = strings.TrimSuffix(file, "."+lang+".md") + ".md"
	}
	if on := anchors[file+"#"+id]; id != "" && on != "" {
		return on + "#" + id, nil
	}
	if id != "" && file == c.Source && lang != english && !here {
		return c.file(english) + "#" + id, nil // a translation that names its original
	}
	if id != "" && file == c.Source {
		return "", fmt.Errorf("%s links to #%s, which is in no chapter", c.Slug, id)
	}
	for _, x := range chapters {
		if x.Source == file {
			return x.file(lang), nil
		}
	}
	if id != "" {
		file += "#" + id
	}
	return b.Repository + "/blob/main/" + file, nil
}

// ids makes the same anchors of headings as GitHub does.
type ids struct{ seen map[string]int }

var notInAnchor = regexp.MustCompile(`[^\p{L}\p{N} _-]`)

// Generate implements parser.IDs.
func (s *ids) Generate(value []byte, _ ast.NodeKind) []byte {
	id := strings.ReplaceAll(notInAnchor.ReplaceAllString(strings.ToLower(strings.TrimSpace(string(value))), ""), " ", "-")
	if s.seen == nil {
		s.seen = map[string]int{}
	}
	s.seen[id]++
	if n := s.seen[id]; n > 1 {
		id = fmt.Sprintf("%s-%d", id, n-1)
	}
	return []byte(id)
}

// Put implements parser.IDs.
func (*ids) Put([]byte) {}
