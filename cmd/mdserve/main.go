// © 2024 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

//go:generate go tool templ fmt .
//go:generate go tool templ generate -include-version=false

package main

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"

	"go.astrophena.name/base/cli"
	"go.astrophena.name/base/logger"
	"go.astrophena.name/base/web"
	"go.astrophena.name/tools/internal/restrict"

	"github.com/landlock-lsm/go-landlock/landlock"
	"rsc.io/markdown"
)

//go:embed static
var staticFS embed.FS

func main() { cli.Main(new(app)) }

type app struct {
	addr string
}

func (a *app) Flags(fs *flag.FlagSet) {
	fs.StringVar(&a.addr, "addr", "localhost:3000", "Listen on `host:port`.")
}

func (a *app) Run(ctx context.Context) error {
	srv, dir, closeRoot, err := a.setup(ctx)
	if err != nil {
		return err
	}
	defer closeRoot()

	logger.Info(ctx, "serving from", slog.String("dir", dir))
	return srv.ListenAndServe(ctx)
}

func (a *app) setup(ctx context.Context) (*web.Server, string, func() error, error) {
	env := cli.GetEnv(ctx)

	if len(env.Args) > 1 {
		return nil, "", nil, fmt.Errorf("%w: expected at most one directory argument", cli.ErrInvalidArgs)
	}
	dir := "."
	if len(env.Args) == 1 {
		dir = env.Args[0]
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, "", nil, err
	}

	// Resolve before sandboxing so the system resolver can use its files and
	// services. The server only needs a numeric address after this point.
	addr, err := net.ResolveTCPAddr("tcp", a.addr)
	if err != nil {
		root.Close()
		return nil, "", nil, err
	}

	restrict.DoUnlessTesting(ctx,
		landlock.RODirs(dir),
		landlock.BindTCP(uint16(addr.Port)),
	)

	s := newServer(addr.String(), root.FS())
	return s.srv, dir, root.Close, nil
}

type server struct {
	md   *markdown.Parser
	srv  *web.Server
	fsys fs.FS
}

func newServer(addr string, fsys fs.FS) *server {
	s := &server{
		md: &markdown.Parser{
			HeadingID:          true,
			Strikethrough:      true,
			TaskList:           true,
			AutoLinkText:       true,
			AutoLinkAssumeHTTP: true,
			Table:              true,
			SmartDot:           true,
			SmartDash:          true,
			SmartQuote:         true,
		},
		fsys: fsys,
	}

	mux := http.NewServeMux()
	mux.Handle("/", s)

	s.srv = &web.Server{
		Addr:     addr,
		Mux:      mux,
		StaticFS: staticFS,
	}
	return s
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := path.Clean(r.URL.Path)
	if p == "/" || p == "." {
		p = s.findIndexFile()
	}
	p = strings.TrimPrefix(p, "/")

	f, err := s.fsys.Open(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			web.RespondError(w, r, web.ErrNotFound)
			return
		}
		web.RespondError(w, r, fmt.Errorf("opening file: %w", err))
		return
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		web.RespondError(w, r, fmt.Errorf("reading file info: %w", err))
		return
	}
	if fi.IsDir() {
		web.RespondError(w, r, web.ErrNotFound)
		return
	}

	if !strings.HasSuffix(p, ".md") {
		if rs, ok := f.(io.ReadSeeker); ok {
			http.ServeContent(w, r, fi.Name(), fi.ModTime(), rs)
			return
		}
		b, err := io.ReadAll(f)
		if err != nil {
			web.RespondError(w, r, fmt.Errorf("reading file: %w", err))
			return
		}
		http.ServeContent(w, r, fi.Name(), fi.ModTime(), bytes.NewReader(b))
		return
	}

	b, err := io.ReadAll(f)
	if err != nil {
		web.RespondError(w, r, fmt.Errorf("reading file: %w", err))
		return
	}

	doc := s.md.Parse(string(b))
	walk(doc.Blocks, transformImageBlock)
	sections := tableOfContents(doc.Blocks)
	intro, content := splitDocument(doc)
	data := pageData{
		title:    parseTitle(doc),
		intro:    intro,
		content:  content,
		sections: sections,
		css:      s.srv.StaticHashName("static/css/app.css"),
		js:       s.srv.StaticHashName("static/js/app.js"),
	}

	var buf bytes.Buffer
	if err := page(data).Render(r.Context(), &buf); err != nil {
		web.RespondError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	buf.WriteTo(w)
}

type pageData struct {
	title, intro, content, css, js string
	sections                       []section
}

// splitDocument separates the opening through the first heading so navigation
// can follow it without parsing the rendered HTML.
func splitDocument(doc *markdown.Document) (intro, content string) {
	for i, b := range doc.Blocks {
		if _, ok := b.(*markdown.Heading); ok {
			intro := markdown.ToHTML(&markdown.Document{
				Blocks: doc.Blocks[:i+1],
			})
			content := markdown.ToHTML(&markdown.Document{
				Blocks: doc.Blocks[i+1:],
			})
			return intro, content
		}
	}
	return "", markdown.ToHTML(doc)
}

type section struct {
	id, text string
}

// tableOfContents assigns missing IDs without replacing explicit anchors.
func tableOfContents(blocks []markdown.Block) []section {
	var headings []*markdown.Heading
	used := make(map[string]bool)
	walk(blocks, func(b markdown.Block) markdown.Block {
		if h, ok := b.(*markdown.Heading); ok {
			used[h.ID] = true
			if h.Level == 2 {
				headings = append(headings, h)
			}
		}
		return b
	})

	sections := make([]section, 0, len(headings))
	for i, h := range headings {
		text := innerText(h.Text.Inline)
		if h.ID == "" {
			id := headingID(text)
			if id == "" {
				id = fmt.Sprintf("section-%d", i+1)
			}
			h.ID = id
			for n := 2; used[h.ID]; n++ {
				h.ID = fmt.Sprintf("%s-%d", id, n)
			}
			used[h.ID] = true
		}
		sections = append(sections, section{
			id:   h.ID,
			text: text,
		})
	}
	return sections
}

func headingID(text string) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return '-'
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' {
			return unicode.ToLower(r)
		}
		return -1
	}, text)
	return strings.Join(strings.FieldsFunc(text, func(r rune) bool {
		return r == '-'
	}), "-")
}

func (s *server) findIndexFile() string {
	for _, candidate := range []string{"index.md", "README.md"} {
		if _, err := fs.Stat(s.fsys, candidate); err == nil {
			return candidate
		}
	}
	// Fall back to index.md so ServeHTTP returns 404.
	return "index.md"
}

func parseTitle(doc *markdown.Document) string {
	for _, b := range doc.Blocks {
		if h, ok := b.(*markdown.Heading); ok {
			return innerText(h.Text.Inline)
		}
	}
	return ""
}

func innerText(inlines []markdown.Inline) string {
	var b strings.Builder
	writeInnerText(&b, inlines)
	return b.String()
}

func writeInnerText(b *strings.Builder, inlines []markdown.Inline) {
	for _, i := range inlines {
		switch v := i.(type) {
		case *markdown.Plain:
			b.WriteString(v.Text)
		case *markdown.Emph:
			writeInnerText(b, v.Inner)
		case *markdown.Strong:
			writeInnerText(b, v.Inner)
		case *markdown.Code:
			b.WriteString(v.Text)
		case *markdown.Link:
			writeInnerText(b, v.Inner)
		case *markdown.Del:
			writeInnerText(b, v.Inner)
		case *markdown.Escaped:
			b.WriteString(v.Plain.Text)
		case *markdown.HTMLTag:
			b.WriteString(v.Text)
		case *markdown.SoftBreak, *markdown.HardBreak:
			b.WriteByte(' ')
		}
	}
}

func transformImageBlock(b markdown.Block) markdown.Block {
	p, ok := b.(*markdown.Paragraph)
	if !ok || len(p.Text.Inline) != 1 {
		return b
	}
	img, ok := p.Text.Inline[0].(*markdown.Image)
	if !ok {
		return b
	}

	alt := innerText(img.Inner)
	return &markdown.HTMLBlock{
		Text: []string{
			"<figure>",
			fmt.Sprintf(`<img src="%s" alt="%s" title="%s">`, html.EscapeString(img.URL), html.EscapeString(alt), html.EscapeString(img.Title)),
			fmt.Sprintf("<figcaption>%s</figcaption>", html.EscapeString(alt)),
			"</figure>",
		},
	}
}

func walk(blocks []markdown.Block, fn func(markdown.Block) markdown.Block) {
	for i, b := range blocks {
		b = fn(b)
		blocks[i] = b
		switch b := b.(type) {
		case *markdown.List:
			for _, block := range b.Items {
				walk(block.(*markdown.Item).Blocks, fn)
			}
		case *markdown.Quote:
			walk(b.Blocks, fn)
		}
	}
}
