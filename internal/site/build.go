package site

import (
	"bytes"
	"cmp"
	"embed"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"html/template"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	gmhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
)

const siteURL = "https://requiem.moe/"

//go:embed page.html archive.html story.html stories.html
var pageFiles embed.FS

var (
	pageTmpl = template.Must(template.ParseFS(pageFiles, "*.html"))
	markdown = goldmark.New(
		goldmark.WithExtensions(
			extension.NewTable(extension.WithTableCellAlignMethod(extension.TableCellAlignAttribute)),
			extension.Strikethrough,
			extension.Linkify,
			extension.TaskList,
			extension.DefinitionList,
			// Several memos share the homepage, so each one's footnote ids
			// carry its own prefix (renderAs) instead of all being fn:1.
			extension.NewFootnote(extension.WithFootnoteIDPrefixFunction(func(n ast.Node) []byte {
				prefix, _ := n.OwnerDocument().Meta()["fn"].(string)
				return []byte(prefix)
			})),
		),
		goldmark.WithParserOptions(parser.WithAutoHeadingID()),
		goldmark.WithRendererOptions(gmhtml.WithUnsafe()),
	)
	// Old bodies carry raw <br> and <a>, so raw HTML is rendered and then
	// sanitized. The editors preview through Preview so they show this exact
	// output.
	sanitizer = func() *bluemonday.Policy {
		p := bluemonday.UGCPolicy().
			RequireNoFollowOnLinks(false).
			RequireNoReferrerOnFullyQualifiedLinks(true).
			AddTargetBlankToFullyQualifiedLinks(true)
		p.AllowElements("kbd")
		p.AllowAttrs("type").Matching(regexp.MustCompile(`^checkbox$`)).OnElements("input")
		p.AllowAttrs("checked", "disabled").OnElements("input")
		p.AllowAttrs("align").Matching(regexp.MustCompile(`^(left|right|center)$`)).OnElements("th", "td")
		p.AllowAttrs("class").Matching(regexp.MustCompile(`^language-[A-Za-z0-9_+-]+$`)).OnElements("code")
		p.AllowAttrs("class").Matching(regexp.MustCompile(`^(footnotes|footnote-ref|footnote-backref)$`)).OnElements("a", "div")
		p.AllowAttrs("role").Matching(regexp.MustCompile(`^doc-(noteref|endnotes|backlink)$`)).OnElements("a", "div")
		return p
	}()
	textOnly = bluemonday.StrictPolicy()
	blockTag = regexp.MustCompile(`(?i)</?(?:p|br|hr|h[1-6]|li|ul|ol|dl|dt|dd|blockquote|pre|table|thead|tbody|tr|td|th|div|figure|figcaption|details|summary|img|video|iframe)\b[^>]*>`)
	// Matched against sanitizer output, which always double-quotes attributes.
	hrefPattern    = regexp.MustCompile(`<a href="([^"]+)"`)
	youtubeIDShape = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
)

type pageData struct {
	Post        ArchivedPost
	URL         string
	Author      string
	Description string
	Image       string
	Stamp       string
	Tags        string
	Body        template.HTML
	LD          template.JS
	Newer       *ArchivedPost
	Older       *ArchivedPost
}

type storyData struct {
	Story       ArchivedStory
	URL         string
	Author      string
	Description string
	Image       string
	Stamp       string
	Updated     string
	Tags        string
	Words       int
	Minutes     int
	Body        template.HTML
	LD          template.JS
	Newer       *ArchivedStory
	Older       *ArchivedStory
}

type archiveRow struct {
	Dir, Title, Date, Stamp string
}

type storyRow struct {
	Dir, Title, Date, Stamp, Summary string
	Words, Minutes                   int
}

type rssItem struct {
	Title       string   `xml:"title"`
	Link        string   `xml:"link"`
	GUID        string   `xml:"guid"`
	PubDate     string   `xml:"pubDate"`
	Author      string   `xml:"dc:creator"`
	Category    []string `xml:"category"`
	Description string   `xml:"description"`
	Content     string   `xml:"content:encoded"`
	date        time.Time
}

type atomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr"`
	Type string `xml:"type,attr"`
}

type rssFeed struct {
	XMLName     xml.Name  `xml:"rss"`
	Version     string    `xml:"version,attr"`
	Atom        string    `xml:"xmlns:atom,attr"`
	Content     string    `xml:"xmlns:content,attr"`
	DC          string    `xml:"xmlns:dc,attr"`
	Title       string    `xml:"channel>title"`
	Link        string    `xml:"channel>link"`
	Self        atomLink  `xml:"channel>atom:link"`
	Description string    `xml:"channel>description"`
	Language    string    `xml:"channel>language"`
	Items       []rssItem `xml:"channel>item"`
}

type sitemapURL struct {
	Loc     string `xml:"loc"`
	LastMod string `xml:"lastmod,omitempty"`
}

func render(body string) ([]byte, error) {
	return renderAs(body, "")
}

// renderAs renders with footnote ids prefixed by fnPrefix.
func renderAs(body, fnPrefix string) ([]byte, error) {
	src := []byte(body)
	doc := markdown.Parser().Parse(text.NewReader(src))
	doc.OwnerDocument().AddMeta("fn", fnPrefix)
	var md bytes.Buffer
	if err := markdown.Renderer().Render(&md, src, doc); err != nil {
		return nil, err
	}
	return sanitizer.SanitizeBytes(md.Bytes()), nil
}

// videosIn lists the YouTube videos rendered links point at: watch, youtu.be,
// shorts, live and embed URLs, once per id.
func videosIn(rendered []byte) []Video {
	var videos []Video
	for _, href := range hrefPattern.FindAllSubmatch(rendered, -1) {
		u, err := url.Parse(html.UnescapeString(string(href[1])))
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
			continue
		}
		var id string
		segs := strings.Split(strings.Trim(u.Path, "/"), "/")
		switch strings.TrimPrefix(u.Hostname(), "www.") {
		case "youtu.be":
			id = segs[0]
		case "youtube.com", "m.youtube.com", "music.youtube.com", "youtube-nocookie.com":
			switch {
			case segs[0] == "watch":
				id = u.Query().Get("v")
			case len(segs) == 2 && (segs[0] == "shorts" || segs[0] == "live" || segs[0] == "embed"):
				id = segs[1]
			}
		}
		if !youtubeIDShape.MatchString(id) || slices.ContainsFunc(videos, func(seen Video) bool { return seen.ID == id }) {
			continue
		}
		v := Video{ID: id}
		// t=90, t=90s and t=1m30s all appear in shared links.
		t := cmp.Or(u.Query().Get("t"), u.Query().Get("start"))
		if t != "" && strings.Trim(t, "0123456789") == "" {
			t += "s"
		}
		if d, err := time.ParseDuration(t); err == nil && d > 0 {
			v.Start = int(d.Seconds())
		}
		videos = append(videos, v)
	}
	return videos
}

// Plain is a markdown body as the text a reader sees, for gallery captions.
func Plain(body string) string {
	// goldmark cannot fail writing to a buffer.
	rendered, _ := render(body)
	return strings.Join(strings.Fields(plain(rendered)), " ")
}

// plain is the text a reader sees in rendered markdown: no markup, link
// targets or scene-break rules. Block tags and <br> become spaces so the words
// either side stay apart; inline tags vanish so "<em>x</em>." stays "x.".
func plain(rendered []byte) string {
	return html.UnescapeString(textOnly.Sanitize(blockTag.ReplaceAllString(string(rendered), " $0")))
}

func Words(body string) int {
	// goldmark cannot fail writing to a buffer.
	rendered, _ := render(body)
	return len(strings.Fields(plain(rendered)))
}

func hashTags(tags []string) string {
	out := make([]string, len(tags))
	for n, t := range tags {
		out[n] = "#" + strings.Join(strings.Fields(strings.ToLower(t)), "-")
	}
	return strings.Join(out, " ")
}

func ldAuthor(name string) map[string]string {
	author := map[string]string{"@type": "Person", "name": name}
	if name == "requiem" {
		author["@id"] = siteURL + "#requiem"
		author["url"] = siteURL
	}
	return author
}

func newFeed(title, link, self, description string, items []rssItem) rssFeed {
	return rssFeed{
		Version:     "2.0",
		Atom:        "http://www.w3.org/2005/Atom",
		Content:     "http://purl.org/rss/1.0/modules/content/",
		DC:          "http://purl.org/dc/elements/1.1/",
		Title:       title,
		Link:        link,
		Self:        atomLink{siteURL + self, "self", "application/rss+xml"},
		Description: description,
		Language:    "en",
		Items:       items,
	}
}

// BuildSite derives everything else from the canonical data files:
// blog/all.json, stories/all.json, gallery/index.json and memos/index.json.
// It writes the summary indexes the homepage reads, each post.json, the
// crawlable pages, feeds, sitemap and llms.txt, fills each memo's html, and
// returns the paths whose bytes changed, so a commit only picks up what this
// build touched. Nothing is written unless every input parses.
func BuildSite() ([]string, error) {
	var posts []ArchivedPost
	var stories []ArchivedStory
	var frames []GalleryEntry
	var memos []Memo
	for _, in := range []struct {
		path string
		v    any
	}{{"blog/all.json", &posts}, {"stories/all.json", &stories}, {"gallery/index.json", &frames}, {"memos/index.json", &memos}} {
		raw, err := os.ReadFile(in.path)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, in.v); err != nil {
			return nil, fmt.Errorf("%s: %w", in.path, err)
		}
	}

	files := map[string][]byte{}
	addJSON := func(path string, v any) error {
		raw, err := encodeJSON(v)
		files[path] = raw
		return err
	}
	entries := make([]BlogEntry, 0, len(posts))
	storyEntries := make([]StoryEntry, 0, len(stories))
	postItems := make([]rssItem, 0, 20)
	storyItems := make([]rssItem, 0, len(stories))
	urls := []sitemapURL{{Loc: siteURL}, {Loc: siteURL + "shrine.html"}, {Loc: siteURL + "blog/"}, {Loc: siteURL + "stories/"}}
	rows := make([]archiveRow, 0, len(posts))
	storyRows := make([]storyRow, 0, len(stories))
	var llms strings.Builder
	llms.WriteString("# ::Requiem\n\n> requiem's corner of cyberspace: a weblog on self-taught development, side projects, mental health and healing, short fiction, plus a photo gallery.\n\n")
	llms.WriteString("Every weblog entry is a static page under " + siteURL + "blog/. The full archive with markdown bodies is " + siteURL + "blog/all.json and the RSS feed is " + siteURL + "feed.xml.\n\n")
	llms.WriteString("Every story is a static page under " + siteURL + "stories/. The full archive with markdown bodies is " + siteURL + "stories/all.json and the stories feed is " + siteURL + "stories.xml.\n\n## Posts\n\n")

	for i, p := range posts {
		if !ValidDir(p.Dir) {
			return nil, fmt.Errorf("blog/all.json: invalid post directory %q", p.Dir)
		}
		date, err := time.Parse(time.RFC3339, p.Date)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p.Dir, err)
		}
		body, err := render(p.Body)
		if err != nil {
			return nil, fmt.Errorf("%s: render markdown: %w", p.Dir, err)
		}
		excerpt := strings.Join(strings.Fields(plain(body)), " ")
		if len(excerpt) > 220 {
			// Cutting at a space keeps a multibyte character whole.
			cut := excerpt[:220]
			excerpt = strings.TrimRight(cut[:strings.LastIndexByte(cut, ' ')+1], " ") + "..."
		}
		entries = append(entries, BlogEntry{p.ID, p.Dir, p.Title, p.Date, p.Tags, excerpt, p.Image})
		if err := addJSON(filepath.Join("blog", p.Dir, "post.json"), p.BlogPost); err != nil {
			return nil, err
		}
		url := siteURL + "blog/" + p.Dir + "/"
		image := siteURL + "assets/og.jpg"
		if p.Image != "" {
			image = url + p.Image
		}
		d := pageData{
			Post:        p,
			URL:         url,
			Author:      cmp.Or(p.Author, "requiem"),
			Description: cmp.Or(excerpt, p.Title),
			Image:       image,
			Stamp:       date.Format("2006.01.02"),
			Tags:        hashTags(p.Tags),
			Body:        template.HTML(body),
		}
		if i > 0 {
			d.Newer = &posts[i-1]
		}
		if i+1 < len(posts) {
			d.Older = &posts[i+1]
		}
		ld, err := json.Marshal(map[string]any{
			"@context":         "https://schema.org",
			"@type":            "BlogPosting",
			"@id":              url + "#post",
			"url":              url,
			"mainEntityOfPage": url,
			"headline":         p.Title,
			"description":      d.Description,
			"datePublished":    p.Date,
			"dateModified":     p.Date,
			"inLanguage":       "en",
			"image":            image,
			"keywords":         p.Tags,
			"author":           ldAuthor(d.Author),
			"isPartOf":         map[string]string{"@id": siteURL + "#site"},
		})
		if err != nil {
			return nil, err
		}
		d.LD = template.JS(ld)
		var page bytes.Buffer
		if err := pageTmpl.ExecuteTemplate(&page, "page.html", d); err != nil {
			return nil, fmt.Errorf("%s: render page: %w", p.Dir, err)
		}
		files[filepath.Join("blog", p.Dir, "index.html")] = page.Bytes()

		// Feed readers refetch the whole file on every poll, so it stays small;
		// the sitemap, archive and llms.txt still list every post.
		if len(postItems) < 20 {
			postItems = append(postItems, rssItem{
				Title:       p.Title,
				Link:        url,
				GUID:        url,
				PubDate:     date.Format(time.RFC1123Z),
				Author:      d.Author,
				Category:    p.Tags,
				Description: d.Description,
				Content:     string(body),
				date:        date,
			})
		}
		urls = append(urls, sitemapURL{Loc: url, LastMod: p.Date})
		rows = append(rows, archiveRow{p.Dir, p.Title, p.Date, d.Stamp})
		fmt.Fprintf(&llms, "- [%s](%s): %s\n", p.Title, url, d.Description)
	}

	if len(stories) > 0 {
		llms.WriteString("\n## Stories\n\n")
	}
	for i, s := range stories {
		if !ValidDir(s.Dir) {
			return nil, fmt.Errorf("stories/all.json: invalid story directory %q", s.Dir)
		}
		date, err := time.Parse(time.RFC3339, s.Date)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", s.Dir, err)
		}
		modified := cmp.Or(s.Updated, s.Date)
		urls[3].LastMod = max(urls[3].LastMod, modified)
		updated, err := time.Parse(time.RFC3339, modified)
		if err != nil {
			return nil, fmt.Errorf("%s: updated: %w", s.Dir, err)
		}
		body, err := render(s.Body)
		if err != nil {
			return nil, fmt.Errorf("%s: render markdown: %w", s.Dir, err)
		}
		url := siteURL + "stories/" + s.Dir + "/"
		image := siteURL + "assets/og.jpg"
		if s.Image != "" {
			image = url + s.Image
		}
		words := len(strings.Fields(plain(body)))
		storyEntries = append(storyEntries, StoryEntry{s.ID, s.Dir, s.Title, s.Date, s.Tags, s.Summary, words, s.Image})
		if err := addJSON(filepath.Join("stories", s.Dir, "post.json"), s.StoryPost); err != nil {
			return nil, err
		}
		d := storyData{
			Story:       s,
			URL:         url,
			Author:      cmp.Or(s.Author, "requiem"),
			Description: cmp.Or(s.Summary, s.Title),
			Image:       image,
			Stamp:       date.Format("2006.01.02"),
			Tags:        hashTags(s.Tags),
			Words:       words,
			Minutes:     max(1, words/230),
			Body:        template.HTML(body),
		}
		if s.Updated != "" {
			d.Updated = updated.Format("2006.01.02")
		}
		if i > 0 {
			d.Newer = &stories[i-1]
		}
		if i+1 < len(stories) {
			d.Older = &stories[i+1]
		}
		ld, err := json.Marshal(map[string]any{
			"@context":         "https://schema.org",
			"@type":            "ShortStory",
			"@id":              url + "#story",
			"url":              url,
			"mainEntityOfPage": url,
			"name":             s.Title,
			"headline":         s.Title,
			"description":      d.Description,
			"datePublished":    s.Date,
			"dateModified":     modified,
			"inLanguage":       "en",
			"image":            image,
			"keywords":         s.Tags,
			"wordCount":        words,
			"timeRequired":     fmt.Sprintf("PT%dM", d.Minutes),
			"author":           ldAuthor(d.Author),
			"isPartOf":         map[string]string{"@id": siteURL + "#site"},
		})
		if err != nil {
			return nil, err
		}
		d.LD = template.JS(ld)
		var page bytes.Buffer
		if err := pageTmpl.ExecuteTemplate(&page, "story.html", d); err != nil {
			return nil, fmt.Errorf("%s: render story: %w", s.Dir, err)
		}
		files[filepath.Join("stories", s.Dir, "index.html")] = page.Bytes()

		storyItems = append(storyItems, rssItem{
			Title:       s.Title,
			Link:        url,
			GUID:        url,
			PubDate:     date.Format(time.RFC1123Z),
			Author:      d.Author,
			Category:    append([]string{"story"}, s.Tags...),
			Description: d.Description,
			Content:     string(body),
			date:        date,
		})
		urls = append(urls, sitemapURL{Loc: url, LastMod: modified})
		storyRows = append(storyRows, storyRow{s.Dir, s.Title, s.Date, d.Stamp, s.Summary, words, d.Minutes})
		fmt.Fprintf(&llms, "- [%s](%s): %s (%d words)\n", s.Title, url, d.Description, words)
	}

	memoIDs := map[int]bool{}
	for _, m := range memos {
		memoIDs[m.ID] = true
	}
	// A memo's pictures are the gallery frames that name it. The index is
	// newest first, so walking it backwards keeps them in upload order.
	attached := map[int][]Frame{}
	for _, f := range slices.Backward(frames) {
		if !ValidDir(f.Dir) {
			return nil, fmt.Errorf("gallery/index.json: invalid frame directory %q", f.Dir)
		}
		// site.js joins these onto the frame's directory.
		for _, name := range []string{f.Image, f.Thumb} {
			if name == "" || name != filepath.Base(name) || strings.HasPrefix(name, ".") {
				return nil, fmt.Errorf("gallery/index.json: frame %d: invalid file name %q", f.ID, name)
			}
		}
		if f.Memo != 0 {
			if !memoIDs[f.Memo] {
				return nil, fmt.Errorf("gallery/index.json: frame %d names memo %d, which does not exist", f.ID, f.Memo)
			}
			dir := "gallery/" + f.Dir + "/"
			attached[f.Memo] = append(attached[f.Memo], Frame{ID: f.ID, Image: dir + f.Image, Thumb: dir + f.Thumb})
		}
		if err := addJSON(filepath.Join("gallery", f.Dir, "post.json"), struct {
			ID      int      `json:"id"`
			Caption string   `json:"caption"`
			Date    string   `json:"date"`
			Tags    []string `json:"tags"`
			Image   string   `json:"image"`
			Thumb   string   `json:"thumb"`
			Memo    int      `json:"memo,omitempty"`
		}{f.ID, f.Caption, f.Date, f.Tags, f.Image, f.Thumb, f.Memo}); err != nil {
			return nil, err
		}
	}
	for n, m := range memos {
		if _, err := time.Parse(time.RFC3339, m.Date); err != nil {
			return nil, fmt.Errorf("memos/index.json: memo %d: %w", m.ID, err)
		}
		body, err := renderAs(m.Body, fmt.Sprintf("m%d-", m.ID))
		if err != nil {
			return nil, fmt.Errorf("memos/index.json: memo %d: render markdown: %w", m.ID, err)
		}
		memos[n].HTML = string(body)
		memos[n].Images = attached[m.ID]
		memos[n].Videos = videosIn(body)
	}
	for path, v := range map[string]any{"memos/index.json": memos, "blog/index.json": entries, "stories/index.json": storyEntries} {
		if err := addJSON(path, v); err != nil {
			return nil, err
		}
	}

	var archive bytes.Buffer
	if err := pageTmpl.ExecuteTemplate(&archive, "archive.html", rows); err != nil {
		return nil, fmt.Errorf("render archive: %w", err)
	}
	files["blog/index.html"] = archive.Bytes()
	var storyList bytes.Buffer
	if err := pageTmpl.ExecuteTemplate(&storyList, "stories.html", storyRows); err != nil {
		return nil, fmt.Errorf("render story list: %w", err)
	}
	files["stories/index.html"] = storyList.Bytes()
	files["llms.txt"] = []byte(llms.String())

	if len(posts) > 0 {
		urls[2].LastMod = posts[0].Date
	}

	// Both lists are already newest first, so a merge keeps the weblog's own
	// order even where its dates are out of sequence.
	merged := make([]rssItem, 0, 20)
	for p, s := 0, 0; len(merged) < 20 && (p < len(postItems) || s < len(storyItems)); {
		if s < len(storyItems) && (p == len(postItems) || storyItems[s].date.After(postItems[p].date)) {
			merged = append(merged, storyItems[s])
			s++
			continue
		}
		merged = append(merged, postItems[p])
		p++
	}
	sitemap := struct {
		XMLName xml.Name     `xml:"urlset"`
		NS      string       `xml:"xmlns,attr"`
		URLs    []sitemapURL `xml:"url"`
	}{NS: "http://www.sitemaps.org/schemas/sitemap/0.9", URLs: urls}
	for path, v := range map[string]any{
		"feed.xml":    newFeed("::Requiem weblog", siteURL, "feed.xml", "requiem's weblog on self-taught development, side projects, mental health and healing.", merged),
		"stories.xml": newFeed("::Requiem stories", siteURL+"stories/", "stories.xml", "requiem's short fiction.", storyItems),
		"sitemap.xml": sitemap,
	} {
		raw, err := xml.MarshalIndent(v, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		files[path] = append([]byte(xml.Header), append(raw, '\n')...)
	}

	// A failed write does not stop the rest, so the rebuild Apply runs after an
	// undo puts back every output it can reach.
	var changed []string
	var errs []error
	for _, path := range slices.Sorted(maps.Keys(files)) {
		if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, files[path]) {
			continue
		}
		if err := WriteFile(path, files[path]); err != nil {
			errs = append(errs, err)
			continue
		}
		changed = append(changed, path)
	}
	return changed, errors.Join(errs...)
}
