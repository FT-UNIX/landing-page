package markdown

import (
	"strings"
	"testing"
)

func TestSanitising(t *testing.T) {
	bad := []string{
		"<script>alert(1)</script>",
		`<img src=x onerror="alert(1)">`,
		`<a href="javascript:alert(1)">x</a>`,
		"[click](javascript:alert(1))",
		"[click](JaVaScRiPt:alert(1))",
		"[click](data:text/html;base64,PHNjcmlwdD5hbGVydCgxKTwvc2NyaXB0Pg==)",
		"![x](javascript:alert(1))",
		`<iframe src="https://evil.example"></iframe>`,
		`<div style="background:url(x)">s</div>`,
		"<svg onload=alert(1)>",
		`<style>body{display:none}</style>`,
		`<form action="https://evil.example"><input name=p></form>`,
	}
	for _, in := range bad {
		out := strings.ToLower(Render(in).HTML)
		for _, needle := range []string{"<script", "onerror", "onload", "javascript:", "data:text", "<iframe", "style=", "<style", "<svg", "<form"} {
			if strings.Contains(out, needle) {
				t.Errorf("input %q produced %q (contains %q)", in, out, needle)
			}
		}
	}
}

func TestMarkup(t *testing.T) {
	r := Render("# Start here\n\nSome *text* with `code`.\n\n```sh\nls -la <dir>\n```\n\n![My setup](/media/abc123.webp)\n\n![tracker](https://evil.example/p.gif)\n\n## Start here\n\n### Deeper\n")
	h := r.HTML
	for _, want := range []string{
		`<h2 id="start-here">Start here <a class="c-anchor" href="#start-here" aria-label="Link to this section">#</a></h2>`,
		`<h2 id="start-here-2">`, // duplicate headings get unique ids; "##" stays h2, "#" becomes h2
		`<h3 id="deeper">`,
		`<div class="c-window c-code">`,
		`<span class="c-window__title">sh</span>`,
		`<button class="c-copy" type="button" aria-live="polite">copy</button>`,
		`ls -la &lt;dir&gt;`,
		`<img src="/media/abc123.webp" alt="My setup" loading="lazy">`,
		`image: tracker</a>`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %q in\n%s", want, h)
		}
	}
	if strings.Contains(h, `<img src="https://evil.example`) {
		t.Error("external image rendered as an image")
	}
	if len(r.Images) != 2 || r.Images[0].Alt != "My setup" {
		t.Errorf("images = %+v", r.Images)
	}
	if r.Words < 5 {
		t.Errorf("words = %d", r.Words)
	}
}

func TestExcerpt(t *testing.T) {
	if got := Excerpt("one two three four five", 12); got != "one two…" {
		t.Errorf("Excerpt = %q", got)
	}
}

func TestImageSizes(t *testing.T) {
	size := func(name string) (int, int, bool) {
		if name == "a.png" {
			return 1600, 900, true
		}
		return 0, 0, false
	}
	got := RenderWith("![a cat](/media/a.png)\n\n[![b](/media/b.png)](https://example.org/)\n", size).HTML
	for _, want := range []string{
		`<a href="/media/a.png"><img src="/media/a.png" alt="a cat" width="1600" height="900" loading="lazy"></a>`,
		`<img src="/media/b.png" alt="b" loading="lazy">`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	if strings.Count(got, "<a ") != 2 {
		t.Errorf("an image inside a link got a second link: %s", got)
	}
	if strings.Contains(Render("![a](/media/a.png)").HTML, "width=") {
		t.Error("Render without sizes added a width")
	}
}

func TestAltKept(t *testing.T) {
	alt := `Clubroom on a phone; the greeting "hi", 12-day streak? 50% done + more`
	got := Render("![" + alt + "](/media/a.png)").HTML
	if !strings.Contains(got, `alt="Clubroom on a phone; the greeting &#34;hi&#34;, 12-day streak? 50% done + more"`) {
		t.Errorf("alt text dropped or changed: %s", got)
	}
}
