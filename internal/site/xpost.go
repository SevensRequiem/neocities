package site

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// XPost is an X post a memo links to, fetched once when the memo is posted so
// the card is served from the site's own files and survives the post being
// deleted. Its images sit in memos/x/<ID>/: avatar.webp, then 1.webp, 2.webp
// and so on, one per Media entry ("photo" or "video", a video being its
// poster frame).
type XPost struct {
	ID    string   `json:"id"`
	User  string   `json:"user"`
	Name  string   `json:"name"`
	Date  string   `json:"date"`
	Text  string   `json:"text"`
	Media []string `json:"media,omitempty"`
}

var (
	xIDShape   = regexp.MustCompile(`^[0-9]{1,19}$`)
	xUserShape = regexp.MustCompile(`^[A-Za-z0-9_]{1,15}$`)
	// Tests point these at a local server.
	xAPI    = "https://cdn.syndication.twimg.com"
	xImages = "https://pbs.twimg.com/"
	// A redirect would leave the two hosts above, so it fails the fetch.
	xClient = &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
)

// xLink reads a post URL on x.com or twitter.com.
func xLink(href string) (string, bool) {
	u, err := url.Parse(href)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return "", false
	}
	switch strings.TrimPrefix(strings.TrimPrefix(u.Hostname(), "www."), "mobile.") {
	case "x.com", "twitter.com":
	default:
		return "", false
	}
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	var id string
	switch {
	case len(segs) >= 3 && (segs[1] == "status" || segs[1] == "statuses"):
		id = segs[2]
	case len(segs) >= 4 && segs[0] == "i" && segs[1] == "web" && segs[2] == "status":
		id = segs[3]
	}
	return id, xIDShape.MatchString(id)
}

// XLinks lists the X posts a body links to, in order, each once.
func XLinks(body string) []string {
	rendered, _, err := render(body)
	if err != nil {
		return nil
	}
	nodes, err := html.ParseFragment(bytes.NewReader(rendered), bodyContext)
	if err != nil {
		return nil
	}
	var ids []string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.DataAtom == atom.A {
			if id, ok := xLink(attr(n, "href")); ok && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	for _, n := range nodes {
		walk(n)
	}
	return ids
}

func validXPost(x XPost) error {
	if !xIDShape.MatchString(x.ID) || !xUserShape.MatchString(x.User) {
		return fmt.Errorf("x post %q: invalid id or user %q", x.ID, x.User)
	}
	if _, err := time.Parse(time.RFC3339, x.Date); err != nil {
		return fmt.Errorf("x post %s: %w", x.ID, err)
	}
	if n := utf8.RuneCountInString(x.Name); n == 0 || n > 100 || utf8.RuneCountInString(x.Text) > 5000 || len(x.Media) > 4 {
		return fmt.Errorf("x post %s: name, text or media out of bounds", x.ID)
	}
	for _, m := range x.Media {
		if m != "photo" && m != "video" {
			return fmt.Errorf("x post %s: invalid media kind %q", x.ID, m)
		}
	}
	return nil
}

// xToken is the token X's embed script sends with each post request: the id
// scaled by π/1e15, printed in base 36 the way V8's Number.toString(36) does
// (DoubleToRadixCString), with every zero and the point dropped. A 19-digit
// id keeps the value under 40000, so the integer part fits an int64.
func xToken(id string) string {
	const digits = "0123456789abcdefghijklmnopqrstuvwxyz"
	v, _ := strconv.ParseFloat(id, 64)
	v = v / 1e15 * math.Pi
	integer := math.Floor(v)
	fraction := v - integer
	delta := max(0.5*(math.Nextafter(v, math.Inf(1))-v), math.SmallestNonzeroFloat64)
	var frac []byte
	for fraction >= delta {
		fraction *= 36
		delta *= 36
		d := int(fraction)
		frac = append(frac, digits[d])
		fraction -= float64(d)
		if (fraction > 0.5 || fraction == 0.5 && d&1 == 1) && fraction+delta > 1 {
			for {
				if len(frac) == 0 {
					integer++
					break
				}
				last := strings.IndexByte(digits, frac[len(frac)-1])
				frac = frac[:len(frac)-1]
				if last+1 < 36 {
					frac = append(frac, digits[last+1])
					break
				}
			}
			break
		}
	}
	return strings.NewReplacer("0", "", ".", "").Replace(strconv.FormatInt(int64(integer), 36) + string(frac))
}

func xGet(ctx context.Context, u string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := xClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("GET %s: status %d", u, resp.StatusCode)
	}
	return resp, nil
}

func xImage(ctx context.Context, src, dst, geometry string) error {
	if !strings.HasPrefix(src, xImages) {
		return fmt.Errorf("image %q is off %s", src, xImages)
	}
	resp, err := xGet(ctx, src)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return Convert(ctx, io.LimitReader(resp.Body, 16<<20), dst, geometry)
}

// FetchXPost reads post id from X's embed endpoint and writes its avatar and
// up to four images into dir as webp. Everything it returns has passed
// validXPost, since the response is X's to shape.
func FetchXPost(ctx context.Context, id, dir string) (XPost, error) {
	if !xIDShape.MatchString(id) {
		return XPost{}, fmt.Errorf("invalid x post id %q", id)
	}
	q := url.Values{"id": {id}, "lang": {"en"}, "token": {xToken(id)}}
	resp, err := xGet(ctx, xAPI+"/tweet-result?"+q.Encode())
	if err != nil {
		return XPost{}, err
	}
	defer resp.Body.Close()
	var raw struct {
		Typename  string `json:"__typename"`
		CreatedAt string `json:"created_at"`
		Text      string `json:"text"`
		Entities  struct {
			URLs []struct {
				URL      string `json:"url"`
				Expanded string `json:"expanded_url"`
			} `json:"urls"`
			Media []struct {
				URL string `json:"url"`
			} `json:"media"`
		} `json:"entities"`
		User struct {
			Name       string `json:"name"`
			ScreenName string `json:"screen_name"`
			Avatar     string `json:"profile_image_url_https"`
		} `json:"user"`
		MediaDetails []struct {
			Type string `json:"type"`
			URL  string `json:"media_url_https"`
		} `json:"mediaDetails"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&raw); err != nil {
		return XPost{}, fmt.Errorf("x post %s: decode: %w", id, err)
	}
	// A deleted or protected post answers 200 with a tombstone or an empty object.
	if raw.Typename != "Tweet" {
		return XPost{}, fmt.Errorf("x post %s: unavailable (%q)", id, raw.Typename)
	}
	date, err := time.Parse(time.RFC3339, raw.CreatedAt)
	if err != nil {
		return XPost{}, fmt.Errorf("x post %s: %w", id, err)
	}
	text := raw.Text
	for _, m := range raw.Entities.Media {
		text = strings.ReplaceAll(text, m.URL, "")
	}
	for _, u := range raw.Entities.URLs {
		text = strings.ReplaceAll(text, u.URL, u.Expanded)
	}
	x := XPost{
		ID:   id,
		User: raw.User.ScreenName,
		Name: strings.TrimSpace(raw.User.Name),
		Date: date.UTC().Format(time.RFC3339),
		Text: strings.TrimSpace(html.UnescapeString(text)),
	}
	details := raw.MediaDetails[:min(len(raw.MediaDetails), 4)]
	for _, m := range details {
		kind := "video"
		if m.Type == "photo" {
			kind = "photo"
		}
		x.Media = append(x.Media, kind)
	}
	if err := validXPost(x); err != nil {
		return XPost{}, err
	}
	// _normal is 48px; _bigger, at 73px, holds up on a dense screen.
	if err := xImage(ctx, strings.Replace(raw.User.Avatar, "_normal.", "_bigger.", 1), filepath.Join(dir, "avatar.webp"), "96x96>"); err != nil {
		return XPost{}, fmt.Errorf("x post %s: avatar: %w", id, err)
	}
	for n, m := range details {
		if err := xImage(ctx, m.URL, filepath.Join(dir, strconv.Itoa(n+1)+".webp"), "1200x1200>"); err != nil {
			return XPost{}, fmt.Errorf("x post %s: image %d: %w", id, n+1, err)
		}
	}
	return x, nil
}

// xpostNode is the card for x. Its image paths are relative to the homepage,
// the only page that shows memos.
func xpostNode(x XPost) *html.Node {
	href := "https://x.com/" + x.User + "/status/" + x.ID
	files := "memos/x/" + x.ID + "/"
	textNode := func(tag, class, s string) *html.Node {
		n := el(tag, "class", class)
		n.AppendChild(&html.Node{Type: html.TextNode, Data: s})
		return n
	}
	card := el("div", "class", "xpost")
	head := el("a", "class", "xpost-head", "href", href)
	head.AppendChild(el("img", "class", "xpost-avatar", "src", files+"avatar.webp", "alt", "", "loading", "lazy"))
	head.AppendChild(textNode("span", "xpost-name", x.Name))
	head.AppendChild(textNode("span", "xpost-user", "@"+x.User))
	card.AppendChild(head)
	if x.Text != "" {
		card.AppendChild(textNode("p", "xpost-text", x.Text))
	}
	if len(x.Media) > 0 {
		grid := el("a", "class", "xpost-media", "href", href)
		for n, kind := range x.Media {
			cell := el("span", "class", "xpost-cell")
			// The sanitizer's alt pattern has no @.
			alt := "image posted by " + x.User
			if kind == "video" {
				cell.Attr[0].Val += " xpost-vid"
				alt = "video posted by " + x.User
			}
			cell.AppendChild(el("img", "class", "xpost-img", "src", files+strconv.Itoa(n+1)+".webp", "alt", alt, "loading", "lazy"))
			grid.AppendChild(cell)
		}
		card.AppendChild(grid)
	}
	date, _ := time.Parse(time.RFC3339, x.Date)
	foot := el("a", "class", "xpost-foot", "href", href)
	stamp := textNode("time", "xpost-date", date.Format("2006.01.02 15:04"))
	stamp.Attr = append(stamp.Attr, html.Attribute{Key: "datetime", Val: x.Date})
	foot.AppendChild(stamp)
	foot.AppendChild(&html.Node{Type: html.TextNode, Data: " :: view on x"})
	card.AppendChild(foot)
	return card
}
