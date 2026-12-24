package site

import (
	"bytes"
	"cmp"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

var (
	youtubeIDShape   = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	youtubeListShape = regexp.MustCompile(`^[A-Za-z0-9_-]{10,64}$`)
	bodyContext      = &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body}
)

// youtubeLink reads a watch, youtu.be, shorts, live, embed or playlist URL. A
// link with both a video and a list counts as the video.
func youtubeLink(href string) (Video, bool) {
	u, err := url.Parse(href)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return Video{}, false
	}
	var id string
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	q := u.Query()
	list := ""
	switch strings.TrimPrefix(u.Hostname(), "www.") {
	case "youtu.be":
		id = segs[0]
	case "youtube.com", "m.youtube.com", "music.youtube.com", "youtube-nocookie.com":
		switch {
		case segs[0] == "watch":
			id, list = q.Get("v"), q.Get("list")
		case segs[0] == "playlist" && len(segs) == 1, len(segs) == 2 && segs[0] == "embed" && segs[1] == "videoseries":
			list = q.Get("list")
		case len(segs) == 2 && (segs[0] == "shorts" || segs[0] == "live" || segs[0] == "embed"):
			id = segs[1]
		}
	}
	if !youtubeIDShape.MatchString(id) {
		if !youtubeListShape.MatchString(list) {
			return Video{}, false
		}
		return Video{List: list}, true
	}
	v := Video{ID: id}
	// t=90, t=90s and t=1m30s all appear in shared links.
	t := cmp.Or(q.Get("t"), q.Get("start"))
	if t != "" && strings.Trim(t, "0123456789") == "" {
		t += "s"
	}
	if d, err := time.ParseDuration(t); err == nil && d > 0 && d < 1000000*time.Second {
		v.Start = int(d.Seconds())
	}
	return v, true
}

func hasClass(n *html.Node, class string) bool {
	for _, a := range n.Attr {
		if a.Key == "class" && a.Val == class {
			return true
		}
	}
	return false
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func text(n *html.Node) string {
	if n.Type == html.TextNode {
		return n.Data
	}
	var sb strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		sb.WriteString(text(c))
	}
	return sb.String()
}

func el(tag string, attrs ...string) *html.Node {
	n := &html.Node{Type: html.ElementNode, Data: tag, DataAtom: atom.Lookup([]byte(tag))}
	for i := 0; i < len(attrs); i += 2 {
		n.Attr = append(n.Attr, html.Attribute{Key: attrs[i], Val: attrs[i+1]})
	}
	return n
}

func embedNode(v Video) *html.Node {
	if v.ID == "" {
		div := el("div", "class", "yt yt-list", "data-yt-list", v.List)
		div.AppendChild(el("a", "class", "yt-play", "href", "https://www.youtube.com/playlist?list="+v.List, "aria-label", "youtube playlist"))
		return div
	}
	div := el("div", "class", "yt", "data-yt-id", v.ID)
	href := "https://www.youtube.com/watch?v=" + v.ID
	if v.Start > 0 {
		clock := fmt.Sprintf("%d:%02d", v.Start/60, v.Start%60)
		if v.Start >= 3600 {
			clock = fmt.Sprintf("%d:%02d:%02d", v.Start/3600, v.Start/60%60, v.Start%60)
		}
		div.Attr = append(div.Attr, html.Attribute{Key: "data-yt-start", Val: strconv.Itoa(v.Start)}, html.Attribute{Key: "data-yt-time", Val: clock})
		href += "&t=" + strconv.Itoa(v.Start) + "s"
	}
	a := el("a", "class", "yt-play", "href", href)
	a.AppendChild(el("img", "class", "yt-thumb", "src", "https://i.ytimg.com/vi/"+v.ID+"/hqdefault.jpg", "alt", "youtube video", "loading", "lazy"))
	div.AppendChild(a)
	return div
}

type embedder struct {
	seen   map[string]bool
	videos []Video
	xposts map[string]XPost
	cards  int
}

// claim returns the embed for a when it is a YouTube link, or an X link the
// body has a fetched post for, not yet embedded in this body.
func (e *embedder) claim(a *html.Node) (*html.Node, bool) {
	if hasClass(a, "yt-play") {
		return nil, false
	}
	href := attr(a, "href")
	if id, ok := xLink(href); ok {
		x, ok := e.xposts[id]
		if !ok || e.seen["x:"+id] {
			return nil, false
		}
		e.seen["x:"+id] = true
		e.cards++
		return xpostNode(x), true
	}
	v, ok := youtubeLink(href)
	if !ok {
		return nil, false
	}
	key := "v:" + v.ID
	if v.ID == "" {
		key = "l:" + v.List
	}
	if e.seen[key] {
		return nil, false
	}
	e.seen[key] = true
	e.videos = append(e.videos, v)
	return embedNode(v), true
}

// bare reports a link whose text is its own address: what a pasted URL becomes.
func bare(a *html.Node) bool {
	strip := func(s string) string {
		s = strings.TrimSpace(s)
		return strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
	}
	return strip(text(a)) == strip(attr(a, "href"))
}

// named collects the embeds of every claimable link inside n, n included.
func (e *embedder) named(n *html.Node) []*html.Node {
	var out []*html.Node
	if n.Type == html.ElementNode && n.DataAtom == atom.A {
		if node, ok := e.claim(n); ok {
			out = append(out, node)
		}
		return out
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		out = append(out, e.named(c)...)
	}
	return out
}

func trimPart(kids []*html.Node) []*html.Node {
	blank := func(n *html.Node) bool {
		return (n.Type == html.TextNode && strings.TrimSpace(n.Data) == "") || (n.Type == html.ElementNode && n.DataAtom == atom.Br)
	}
	for len(kids) > 0 && blank(kids[0]) {
		kids = kids[1:]
	}
	for len(kids) > 0 && blank(kids[len(kids)-1]) {
		kids = kids[:len(kids)-1]
	}
	if len(kids) == 0 {
		return kids
	}
	if kids[0].Type == html.TextNode {
		kids[0].Data = strings.TrimLeft(kids[0].Data, " \t\r\n")
	}
	if last := kids[len(kids)-1]; last.Type == html.TextNode {
		last.Data = strings.TrimRight(last.Data, " \t\r\n")
	}
	return kids
}

// endsLine reports whether next, the node after a link, starts a new line or
// ends the paragraph, so a URL in the middle of a sentence is never split out.
func endsLine(next *html.Node) bool {
	switch {
	case next == nil, next.Type == html.ElementNode && next.DataAtom == atom.Br:
		return true
	case next.Type == html.TextNode:
		rest := strings.TrimLeft(next.Data, " \t\r")
		return rest == "" || rest[0] == '\n'
	}
	return false
}

// paragraph splits p around its bare links so each embed sits where its URL was.
func (e *embedder) paragraph(p *html.Node) []*html.Node {
	var out, kids, pending []*html.Node
	split := false
	flush := func() {
		if split {
			kids = trimPart(kids)
		}
		if len(kids) > 0 {
			part := el("p")
			part.Attr = p.Attr
			for _, k := range kids {
				part.AppendChild(k)
			}
			out = append(out, part)
		}
		out = append(out, pending...)
		kids, pending = nil, nil
	}
	for c := p.FirstChild; c != nil; {
		next := c.NextSibling
		p.RemoveChild(c)
		if c.Type == html.ElementNode && c.DataAtom == atom.A && bare(c) && endsLine(next) {
			if node, ok := e.claim(c); ok {
				split = true
				flush()
				out = append(out, node)
				c = next
				continue
			}
		}
		pending = append(pending, e.named(c)...)
		kids = append(kids, c)
		c = next
	}
	flush()
	return out
}

// embed puts a lite YouTube embed where each video link is, and a card where
// each X link with a fetched post is. A bare URL paragraph is split around
// it; a named link stays and its embed follows its block. It runs on
// sanitized HTML, and its output goes through the sanitizer again, so only
// the markup in embedNode and xpostNode survives.
func embed(rendered []byte, xposts []XPost) ([]byte, []Video) {
	nodes, err := html.ParseFragment(bytes.NewReader(rendered), bodyContext)
	if err != nil {
		return rendered, nil
	}
	e := &embedder{seen: map[string]bool{}, xposts: map[string]XPost{}}
	for _, x := range xposts {
		e.xposts[x.ID] = x
	}
	var out []*html.Node
	for _, n := range nodes {
		if n.Type == html.ElementNode && n.DataAtom == atom.P {
			out = append(out, e.paragraph(n)...)
			continue
		}
		out = append(out, n)
		out = append(out, e.named(n)...)
	}
	if len(e.videos) == 0 && e.cards == 0 {
		return rendered, nil
	}
	var buf bytes.Buffer
	for _, n := range out {
		if err := html.Render(&buf, n); err != nil {
			return rendered, nil
		}
	}
	return buf.Bytes(), e.videos
}
