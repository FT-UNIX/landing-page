package markdown

import (
	"html"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/util"
)

// Screenshots in posts are laid out by shape (the UX spec's "c-shot" block). A paragraph that
// holds only an uploaded image becomes a figure whose class comes from the image's stored size:
//
//	height/width >= 1.6         c-shot--tall    a phone; caption under it; floats beside the text
//	0.9 <= height/width < 1.6   c-shot--side    a small window; floats beside the text
//	height/width < 0.9          c-shot--window  a window across the column; c-shot--wide from 2400 px
//	size unknown                c-shot--window
//
// The caption is the Markdown title, ![alt](src "caption"). Two or more window figures in a row
// are tiled in one c-shots row. A float wraps the text after it, so a floating figure written
// after a paragraph, with no paragraph after it, moves above that paragraph.

type shotKind int

const (
	shotWindow shotKind = iota
	shotWide
	shotSide
	shotTall
)

func (k shotKind) class() string {
	switch k {
	case shotTall:
		return "c-shot c-shot--tall"
	case shotSide:
		return "c-shot c-shot--window c-shot--side"
	case shotWide:
		return "c-shot c-shot--window c-shot--wide"
	}
	return "c-shot c-shot--window"
}

func (k shotKind) floats() bool { return k == shotTall || k == shotSide }

// shot is a figure around one image.
type shot struct {
	ast.BaseBlock
	kind    shotKind
	caption string
}

var kindShot = ast.NewNodeKind("Shot")

func (n *shot) Kind() ast.NodeKind         { return kindShot }
func (n *shot) Dump(src []byte, level int) { ast.DumpHelper(n, src, level, nil, nil) }

// shots is a row of tiled window figures.
type shots struct{ ast.BaseBlock }

var kindShots = ast.NewNodeKind("Shots")

func (n *shots) Kind() ast.NodeKind         { return kindShots }
func (n *shots) Dump(src []byte, level int) { ast.DumpHelper(n, src, level, nil, nil) }

// imageOnly returns the image when a paragraph holds one uploaded image and nothing else.
func imageOnly(n ast.Node) *ast.Image {
	p, ok := n.(*ast.Paragraph)
	if !ok || p.ChildCount() != 1 {
		return nil
	}
	img, ok := p.FirstChild().(*ast.Image)
	if !ok || !LocalImage(string(img.Destination)) {
		return nil
	}
	return img
}

func kindOf(img *ast.Image) shotKind {
	wv, ok := img.AttributeString("width")
	if !ok {
		return shotWindow
	}
	w, h := wv.(int), 0
	if hv, ok := img.AttributeString("height"); ok {
		h = hv.(int)
	}
	r := float64(h) / float64(w)
	switch {
	case r >= 1.6:
		return shotTall
	case r >= 0.9:
		return shotSide
	case w >= 2400:
		return shotWide
	}
	return shotWindow
}

// layoutShots rewrites the document's top-level blocks. Images in lists or quotes stay inline.
func layoutShots(doc ast.Node, src []byte) {
	for n := doc.FirstChild(); n != nil; {
		next := n.NextSibling()
		if img := imageOnly(n); img != nil {
			s := &shot{kind: kindOf(img), caption: string(img.Title)}
			doc.ReplaceChild(doc, n, s)
			s.AppendChild(s, img) // moves the image out of the paragraph
		}
		n = next
	}
	// Tile runs of two or more window figures.
	for n := doc.FirstChild(); n != nil; {
		var run []*shot
		for m := n; m != nil; m = m.NextSibling() {
			s, ok := m.(*shot)
			if !ok || s.kind.floats() {
				break
			}
			run = append(run, s)
		}
		if len(run) < 2 {
			n = n.NextSibling()
			continue
		}
		row := &shots{}
		after := run[len(run)-1].NextSibling()
		doc.InsertBefore(doc, run[0], row)
		for _, s := range run {
			if s.kind == shotWide {
				s.kind = shotWindow // the row itself spans the cover's width
			}
			row.AppendChild(row, s)
		}
		if after == nil {
			break
		}
		n = after
	}
	// Floats wrap the text after them.
	for n := doc.FirstChild(); n != nil; n = n.NextSibling() {
		s, ok := n.(*shot)
		if !ok || !s.kind.floats() {
			continue
		}
		prev, isPara := s.PreviousSibling().(*ast.Paragraph)
		if !isPara {
			continue
		}
		if _, nextPara := s.NextSibling().(*ast.Paragraph); nextPara {
			continue // it already has text to wrap
		}
		doc.InsertBefore(doc, prev, s)
		n = prev // carry on after the paragraph that was passed
	}
}

func (r *nodes) shot(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	s := n.(*shot)
	if entering {
		w.WriteString(`<figure class="` + s.kind.class() + `">`)
		if s.kind != shotTall {
			w.WriteString(`<figcaption class="c-shot__bar"><span class="c-dots" aria-hidden="true"><i></i><i></i><i></i></span>`)
			if s.caption != "" {
				w.WriteString(`<span class="c-shot__title">` + html.EscapeString(s.caption) + `</span>`)
			}
			w.WriteString(`</figcaption>`)
		}
		return ast.WalkContinue, nil
	}
	if s.kind == shotTall && s.caption != "" {
		w.WriteString(`<figcaption>` + html.EscapeString(s.caption) + `</figcaption>`)
	}
	w.WriteString("</figure>\n")
	return ast.WalkContinue, nil
}

func (r *nodes) shots(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		w.WriteString(`<div class="c-shots">`)
	} else {
		w.WriteString("</div>\n")
	}
	return ast.WalkContinue, nil
}
