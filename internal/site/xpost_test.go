package site

import (
	"bytes"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Expected tokens are node's ((Number(id)/1e15)*Math.PI).toString(36) with
// zeros and the point removed, the formula X's embed script uses.
func TestXToken_MatchesV8(t *testing.T) {
	for id, want := range map[string]string{
		"20":                  "6dq1a2xwd93",
		"1":                   "bhi2ay3f28n",
		"1585341984679469056": "3uchycv2wqc",
		"1862893216470880413": "4ikg9bvahpc",
		"999999999999999999":  "2f9lc2ug9mm",
		"1234567890123456789": "2zqic77uqyk",
		"463440424141459456":  "14fxvks611f",
	} {
		if got := xToken(id); got != want {
			t.Errorf("xToken(%s) = %q, want %q", id, got, want)
		}
	}
}

func TestXLink(t *testing.T) {
	for href, want := range map[string]string{
		"https://x.com/someone/status/1585341984679469056":     "1585341984679469056",
		"https://twitter.com/someone/status/20?s=20":           "20",
		"https://mobile.twitter.com/someone/status/20/photo/1": "20",
		"https://www.x.com/i/web/status/20":                    "20",
		"https://x.com/someone":                                "",
		"https://x.com/someone/status/abc":                     "",
		"https://x.com/someone/status/12345678901234567890":    "",
		"https://evil.example/someone/status/20":               "",
		"https://x.com.evil.example/someone/status/20":         "",
		"javascript://x.com/someone/status/20":                 "",
	} {
		got, ok := xLink(href)
		if ok != (want != "") || got != want && ok {
			t.Errorf("xLink(%q) = %q, %v; want %q", href, got, ok, want)
		}
	}
}

func TestRender_XPostCard(t *testing.T) {
	x := XPost{ID: "20", User: "someone", Name: "<b>Some</b> One", Date: "2006-03-21T20:50:14Z", Text: "just setting up\n<script>alert(1)</script>", Media: []string{"photo", "video"}}
	body := "look\n\nhttps://x.com/someone/status/20\n\nand https://x.com/other/status/21 stays a link\n\n<div class=\"xpost\">fake</div>"
	got, _, err := renderAs(body, "", []XPost{x})
	if err != nil {
		t.Fatal(err)
	}
	out := string(got)
	for _, want := range []string{
		`<div class="xpost"><a class="xpost-head" href="https://x.com/someone/status/20"`,
		`<img class="xpost-avatar" src="memos/x/20/avatar.webp" alt="" loading="lazy"/>`,
		`<span class="xpost-name">&lt;b&gt;Some&lt;/b&gt; One</span><span class="xpost-user">@someone</span>`,
		"<p class=\"xpost-text\">just setting up\n&lt;script&gt;alert(1)&lt;/script&gt;</p>",
		`<span class="xpost-cell"><img class="xpost-img" src="memos/x/20/1.webp" alt="image posted by someone" loading="lazy"/></span>`,
		`<span class="xpost-cell xpost-vid"><img class="xpost-img" src="memos/x/20/2.webp"`,
		`<time class="xpost-date" datetime="2006-03-21T20:50:14Z">2006.03.21 20:50</time> :: view on x</a></div>`,
		`<a href="https://x.com/other/status/21"`,
		`<div>fake</div>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("render missing %q\n%s", want, out)
		}
	}
	if strings.Count(out, `class="xpost"`) != 1 || strings.Contains(out, "<p>https://x.com/someone") {
		t.Errorf("want exactly one card in place of the bare link:\n%s", out)
	}
}

func TestXLinks(t *testing.T) {
	got := XLinks("https://x.com/a/status/2 and [again](https://twitter.com/a/status/2), https://x.com/b/status/3, https://youtu.be/dQw4w9WgXcQ")
	if !reflect.DeepEqual(got, []string{"2", "3"}) {
		t.Errorf("XLinks = %q", got)
	}
}

func TestFetchXPost(t *testing.T) {
	needTools(t)
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 400, 300))); err != nil {
		t.Fatal(err)
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/tweet-result" && r.URL.Query().Get("token") == xToken(r.URL.Query().Get("id")):
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("id") {
			case "20":
				_, _ = w.Write([]byte(`{"__typename":"Tweet","created_at":"2006-03-21T20:50:14.000Z",
					"text":"fish &amp; chips https://t.co/aaa https://t.co/med",
					"entities":{"urls":[{"url":"https://t.co/aaa","expanded_url":"https://example.com/fish"}],"media":[{"url":"https://t.co/med"}]},
					"user":{"name":"Some One","screen_name":"someone","profile_image_url_https":"` + srv.URL + `/img/a_normal.png"},
					"mediaDetails":[{"type":"photo","media_url_https":"` + srv.URL + `/img/p.png"},{"type":"animated_gif","media_url_https":"` + srv.URL + `/img/p.png"}]}`))
			case "21":
				_, _ = w.Write([]byte(`{"__typename":"TweetTombstone"}`))
			case "22":
				_, _ = w.Write([]byte(`{"__typename":"Tweet","created_at":"2006-03-21T20:50:14.000Z","text":"x",
					"user":{"name":"Some One","screen_name":"someone","profile_image_url_https":"https://evil.example/a.png"}}`))
			}
		case r.URL.Path == "/img/a_bigger.png" || r.URL.Path == "/img/p.png":
			_, _ = w.Write(img.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	api, images := xAPI, xImages
	xAPI, xImages = srv.URL, srv.URL+"/img/"
	defer func() { xAPI, xImages = api, images }()

	dir := t.TempDir()
	x, err := FetchXPost(t.Context(), "20", dir)
	if err != nil {
		t.Fatal(err)
	}
	want := XPost{ID: "20", User: "someone", Name: "Some One", Date: "2006-03-21T20:50:14Z", Text: "fish & chips https://example.com/fish", Media: []string{"photo", "video"}}
	if !reflect.DeepEqual(x, want) {
		t.Errorf("FetchXPost = %+v\nwant %+v", x, want)
	}
	for _, name := range []string{"avatar.webp", "1.webp", "2.webp"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Error(err)
		}
	}
	if got := ident(t, "%w", filepath.Join(dir, "avatar.webp")); got != "96" {
		t.Errorf("avatar width = %s, want 96", got)
	}
	for _, id := range []string{"21", "22", "23", "../20"} {
		if _, err := FetchXPost(t.Context(), id, t.TempDir()); err == nil {
			t.Errorf("FetchXPost(%s) succeeded", id)
		}
	}
}
