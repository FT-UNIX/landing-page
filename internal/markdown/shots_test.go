package markdown

import (
	"regexp"
	"strings"
	"testing"
)

// sizes: tall 780x1688, side 1000x1100, window 1600x900, wide 3200x1800, unknown none.
func shotSizes(name string) (int, int, bool) {
	switch name {
	case "tall.png":
		return 780, 1688, true
	case "side.png":
		return 1000, 1100, true
	case "win.png", "win2.png":
		return 1600, 900, true
	case "wide.png":
		return 3200, 1800, true
	}
	return 0, 0, false
}

// outline reduces the HTML to its block structure: p, h2, figure classes, rows.
func outline(h string) string {
	re := regexp.MustCompile(`<(p|h2|ul|div class="c-shots"|figure class="[^"]*")(?: id="[^"]*")?>|</div>`)
	var out []string
	for _, m := range re.FindAllStringSubmatch(h, -1) {
		t := m[1]
		if m[0] == "</div>" {
			t = "/row"
		}
		t = strings.TrimPrefix(t, `figure class="c-shot c-shot--`)
		t = strings.TrimSuffix(t, `"`)
		t = strings.ReplaceAll(t, ` c-shot--`, "+")
		t = strings.ReplaceAll(t, `div class="c-shots`, "row")
		out = append(out, t)
	}
	return strings.Join(out, " ")
}

func TestShotKinds(t *testing.T) {
	for name, want := range map[string]string{
		"tall": "tall", "side": "window+side", "win": "window", "wide": "window+wide", "unknown": "window",
	} {
		got := outline(RenderWith("![a](/media/"+name+".png)\n", shotSizes).HTML)
		if got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
}

func TestShotCaptions(t *testing.T) {
	h := RenderWith(`![alt text](/media/win.png "a <b>profile</b>")`+"\n", shotSizes).HTML
	want := `<figure class="c-shot c-shot--window"><figcaption class="c-shot__bar"><span class="c-dots" aria-hidden="true"><i></i><i></i><i></i></span><span class="c-shot__title">a &lt;b&gt;profile&lt;/b&gt;</span></figcaption><a href="/media/win.png"><img src="/media/win.png" alt="alt text" width="1600" height="900" loading="lazy"></a></figure>`
	if !strings.Contains(h, want) {
		t.Errorf("window with caption:\n got %s\nwant %s", h, want)
	}
	h = RenderWith("![x](/media/win.png)\n", shotSizes).HTML
	if !strings.Contains(h, `<i></i></span></figcaption>`) || strings.Contains(h, "c-shot__title") {
		t.Errorf("window without caption keeps the dots only: %s", h)
	}
	h = RenderWith(`![x](/media/tall.png "Home on a phone")`+"\n", shotSizes).HTML
	if !strings.Contains(h, `</a><figcaption>Home on a phone</figcaption></figure>`) || strings.Contains(h, "c-shot__bar") {
		t.Errorf("tall caption goes under the image: %s", h)
	}
	if h := RenderWith("![x](/media/tall.png)\n", shotSizes).HTML; strings.Contains(h, "figcaption") {
		t.Errorf("tall without caption has no figcaption: %s", h)
	}
}

func TestShotLayout(t *testing.T) {
	for _, c := range []struct{ name, md, want string }{
		{"two windows tile", "![a](/media/win.png)\n\n![b](/media/wide.png)\n\ntext\n", "row window window /row p"},
		{"one window stays alone", "text\n\n![a](/media/win.png)\n\ntext\n", "p window p"},
		{"a float ends a run", "![a](/media/win.png)\n\n![b](/media/side.png)\n\ntext\n", "window window+side p"},
		{"float written after its paragraph moves up", "## A\n\ntext\n\n![a](/media/tall.png)\n\n## B\n", "h2 tall p h2"},
		{"float at the end moves up", "text\n\n![a](/media/side.png)\n", "window+side p"},
		{"float followed by text stays", "one\n\n![a](/media/tall.png)\n\ntwo\n", "p tall p"},
		{"float after a heading stays", "## A\n\n![a](/media/tall.png)\n\n## B\n", "h2 tall h2"},
		{"image with text stays inline", "see ![a](/media/win.png) here\n", "p"},
		{"image in a list stays inline", "- ![a](/media/win.png)\n", "ul"},
		{"linked image stays inline", "[![a](/media/win.png)](https://example.org/)\n", "p"},
	} {
		if got := outline(RenderWith(c.md, shotSizes).HTML); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
