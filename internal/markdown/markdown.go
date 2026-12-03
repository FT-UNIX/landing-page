// Package markdown turns a post's Markdown into safe HTML in the site's markup: headings with
// anchor links, code blocks in a terminal window with a copy button, images only from the
// site's own /media/. Raw HTML in a post is never passed through, and the result goes through
// an allow-list sanitiser as a second line of defence.
package markdown

import (
	"bytes"
	"fmt"
	"html"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Result is a rendered post body.
type Result struct {
	HTML   string
	Words  int
	Images []Image // every image the body references, in order
}

// Image is an image reference found in the body.
type Image struct {
	Src string
	Alt string
}

// ReadingMinutes estimates reading time at 200 words a minute, at least 1.
func (r Result) ReadingMinutes() int { return max(1, (r.Words+199)/200) }

var md = goldmark.New(
	goldmark.WithExtensions(extension.Table, extension.Strikethrough, extension.Linkify, extension.TaskList),
	goldmark.WithParserOptions(parser.WithAutoHeadingID()),
	goldmark.WithRendererOptions(renderer.WithNodeRenderers(util.Prioritized(&nodes{}, 100))),
)

var policy = func() *bluemonday.Policy {
	p := bluemonday.UGCPolicy()
	p.AllowAttrs("class").Matching(regexp.MustCompile(`^(c-window c-code|c-window__bar|c-window__title|c-window__body|c-dots|c-copy|c-anchor)$`)).
		OnElements("div", "span", "button", "a")
	p.AllowAttrs("type").Matching(regexp.MustCompile(`^button$`)).OnElements("button")
	p.AllowAttrs("aria-hidden").Matching(regexp.MustCompile(`^true$`)).OnElements("span")
	p.AllowAttrs("aria-label").OnElements("a")
	p.AllowAttrs("aria-live").Matching(regexp.MustCompile(`^polite$`)).OnElements("button")
	p.AllowElements("button", "i", "figure", "figcaption")
	p.AllowAttrs("id").Matching(regexp.MustCompile(`^[a-z0-9-]{1,80}$`)).OnElements("h2", "h3", "h4", "h5", "h6")
	p.AllowAttrs("loading").Matching(regexp.MustCompile(`^lazy$`)).OnElements("img")
	p.AllowAttrs("src").Matching(regexp.MustCompile(`^/media/[A-Za-z0-9._-]+$`)).OnElements("img")
	p.AllowAttrs("checked", "disabled").OnElements("input")
	p.AllowAttrs("type").Matching(regexp.MustCompile(`^checkbox$`)).OnElements("input")
	p.RequireNoFollowOnLinks(false) // UGCPolicy adds it everywhere, even to #anchors
	p.RequireNoFollowOnFullyQualifiedLinks(true)
	p.AllowURLSchemes("http", "https", "mailto")
	return p
}()

// Render converts Markdown to sanitised HTML.
func Render(src string) Result {
	var buf bytes.Buffer
	ctx := parser.NewContext(parser.WithIDs(&ids{seen: map[string]int{}}))
	doc := md.Parser().Parse(text.NewReader([]byte(src)), parser.WithContext(ctx))
	var res Result
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.Text:
			res.Words += len(strings.Fields(string(n.Segment.Value([]byte(src)))))
		case *ast.Image:
			res.Images = append(res.Images, Image{Src: string(n.Destination), Alt: plainText(n, []byte(src))})
		}
		return ast.WalkContinue, nil
	})
	if err := md.Renderer().Render(&buf, []byte(src), doc); err != nil {
		return Result{HTML: "<p>This post could not be rendered.</p>"}
	}
	res.HTML = policy.Sanitize(buf.String())
	return res
}

// LocalImage reports whether an image source is one of the site's uploads.
func LocalImage(src string) bool { return localImg.MatchString(src) }

var localImg = regexp.MustCompile(`^/media/[A-Za-z0-9._-]+$`)

// ---- custom node renderers ----

type nodes struct{}

func (r *nodes) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindHeading, r.heading)
	reg.Register(ast.KindFencedCodeBlock, r.code)
	reg.Register(ast.KindCodeBlock, r.code)
	reg.Register(ast.KindImage, r.image)
}

func (r *nodes) heading(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	h := n.(*ast.Heading)
	level := max(h.Level, 2) // the post title is the page's only h1, so "#" in a post becomes an h2

	id := ""
	if v, ok := h.AttributeString("id"); ok {
		if b, ok := v.([]byte); ok {
			id = string(b)
		}
	}
	if entering {
		if id != "" {
			fmt.Fprintf(w, `<h%d id="%s">`, level, html.EscapeString(id))
		} else {
			fmt.Fprintf(w, `<h%d>`, level)
		}
		return ast.WalkContinue, nil
	}
	if id != "" {
		fmt.Fprintf(w, ` <a class="c-anchor" href="#%s" aria-label="Link to this section">#</a>`, html.EscapeString(id))
	}
	fmt.Fprintf(w, "</h%d>\n", level)
	return ast.WalkContinue, nil
}

func (r *nodes) code(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	title := "shell"
	if f, ok := n.(*ast.FencedCodeBlock); ok {
		if lang := f.Language(src); len(lang) > 0 {
			title = string(lang)
		}
	}
	w.WriteString(`<div class="c-window c-code"><div class="c-window__bar"><span class="c-dots" aria-hidden="true"><i></i><i></i><i></i></span>`)
	fmt.Fprintf(w, `<span class="c-window__title">%s</span>`, html.EscapeString(title))
	w.WriteString(`<button class="c-copy" type="button" aria-live="polite">copy</button></div><div class="c-window__body"><pre><code>`)
	var code strings.Builder
	lines := n.Lines()
	for i := 0; i < lines.Len(); i++ {
		seg := lines.At(i)
		code.Write(seg.Value(src))
	}
	w.WriteString(html.EscapeString(strings.TrimRight(code.String(), "\n")))
	w.WriteString("</code></pre></div></div>\n")
	return ast.WalkSkipChildren, nil
}

func (r *nodes) image(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	img := n.(*ast.Image)
	alt := plainText(img, src)
	dest := string(img.Destination)
	if !LocalImage(dest) {
		// Images from other sites would let them track readers, and the CSP blocks them anyway.
		// Show a plain link instead.
		label := alt
		if label == "" {
			label = dest
		}
		fmt.Fprintf(w, `<a href="%s">%s</a>`, html.EscapeString(dest), html.EscapeString("image: "+label))
		return ast.WalkSkipChildren, nil
	}
	fmt.Fprintf(w, `<img src="%s" alt="%s" loading="lazy">`, html.EscapeString(dest), html.EscapeString(alt))
	return ast.WalkSkipChildren, nil
}

func plainText(n ast.Node, src []byte) string {
	var b strings.Builder
	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if t, ok := c.(*ast.Text); ok && entering {
			b.Write(t.Segment.Value(src))
		}
		return ast.WalkContinue, nil
	})
	return b.String()
}

// ids makes heading ids: lower-case ASCII words joined by hyphens, unique within a post.
type ids struct{ seen map[string]int }

func (g *ids) Generate(value []byte, kind ast.NodeKind) []byte {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(string(value)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			dash = false
		default:
			dash = true
		}
	}
	id := b.String()
	if len(id) > 60 {
		id = strings.Trim(id[:60], "-")
	}
	if id == "" {
		id = "section"
	}
	g.seen[id]++
	if n := g.seen[id]; n > 1 {
		id = fmt.Sprintf("%s-%d", id, n)
	}
	return []byte(id)
}

func (g *ids) Put(value []byte) { g.seen[string(value)]++ }

// Excerpt shortens plain text to about n characters on a word boundary.
func Excerpt(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)[:n]
	if i := strings.LastIndexByte(string(r), ' '); i > n/2 {
		return string(r)[:i] + "…"
	}
	return string(r) + "…"
}
