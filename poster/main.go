package main

import (
	"bytes"
	"cmp"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"neocities/internal/site"
)

//go:embed ui.html
var uiHTML string

//go:embed ui.css ui.js
var uiFiles embed.FS

var qaClient = &http.Client{Timeout: 10 * time.Second}

func main() {
	build := flag.Bool("build", false, "rebuild the static blog and story pages, archives, feeds, sitemap, llms.txt and memo html, then exit")
	flag.Parse()
	for _, p := range []string{"blog/all.json", "gallery/index.json", "stories/all.json", "memos/index.json"} {
		if _, err := os.Stat(p); err != nil {
			fmt.Fprintln(os.Stderr, "run from the site root: go run ./poster")
			os.Exit(2)
		}
	}
	if *build {
		lock, err := site.LockSite()
		if err != nil {
			fmt.Fprintln(os.Stderr, "lock site:", err)
			os.Exit(1)
		}
		defer lock.Close()
		changed, err := site.BuildSite()
		for _, path := range changed {
			fmt.Println(path)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	// poster/.env keeps QA_TOKEN across restarts; variables already in the
	// environment win so a one-off override still works.
	if raw, err := os.ReadFile("poster/.env"); err == nil {
		for line := range strings.Lines(string(raw)) {
			key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
			key = strings.TrimSpace(key)
			if !ok || key == "" || strings.HasPrefix(key, "#") {
				continue
			}
			if _, set := os.LookupEnv(key); !set {
				_ = os.Setenv(key, strings.Trim(strings.TrimSpace(value), `"'`))
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(os.Stderr, "read poster/.env:", err)
		os.Exit(1)
	}
	if _, err := exec.LookPath("magick"); err != nil {
		fmt.Fprintln(os.Stderr, "magick (ImageMagick 7) is required for webp conversion")
		os.Exit(1)
	}

	ln, host, token, err := site.Listen()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	page := template.Must(template.New("ui").Parse(uiHTML))
	auth := site.Auth(host, token)

	mux := http.NewServeMux()
	site.Mount(mux)
	mux.Handle("GET /ui.css", http.FileServerFS(uiFiles))
	mux.Handle("GET /ui.js", http.FileServerFS(uiFiles))
	mux.HandleFunc("GET /{$}", site.UI(page, host, func() (any, error) {
		raw, err := os.ReadFile("blog/index.json")
		if err != nil {
			return nil, err
		}
		var entries []site.BlogEntry
		if err := json.Unmarshal(raw, &entries); err != nil {
			return nil, fmt.Errorf("blog/index.json: %w", err)
		}
		uses := map[string]int{}
		for _, e := range entries {
			for _, t := range e.Tags {
				uses[t]++
			}
		}
		tags := slices.SortedFunc(maps.Keys(uses), func(a, b string) int {
			return cmp.Or(cmp.Compare(uses[b], uses[a]), cmp.Compare(a, b))
		})
		tagJSON, err := json.Marshal(tags)
		if err != nil {
			return nil, err
		}
		// The previews number the card the way the post will be numbered.
		_, _, nextPost, err := site.ReadIndex("blog/all.json")
		if err != nil {
			return nil, err
		}
		_, _, nextMemo, err := site.ReadIndex("memos/index.json")
		return map[string]any{"Token": token, "Tags": string(tagJSON), "NextPost": nextPost, "NextMemo": nextMemo}, err
	}))
	mux.HandleFunc("POST /preview", auth(site.Preview))
	mux.HandleFunc("POST /blog", auth(site.Locked(postBlog)))
	mux.HandleFunc("POST /share", auth(site.Locked(postShare)))
	mux.HandleFunc("GET /qa/inbox", auth(proxyQA))
	mux.HandleFunc("PUT /qa/{id}", auth(proxyQA))
	mux.HandleFunc("DELETE /qa/{id}", auth(proxyQA))

	if err := site.Serve(ln, mux); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func postBlog(w http.ResponseWriter, r *http.Request) {
	title := strings.TrimSpace(r.FormValue("title"))
	body := strings.TrimRight(strings.ReplaceAll(r.FormValue("body"), "\r\n", "\n"), " \t\n")
	if title == "" || body == "" {
		site.Reply(w, http.StatusBadRequest, "error", "title and body are required")
		return
	}
	raw, archive, id, err := site.ReadIndex("blog/all.json")
	if err != nil {
		site.Fail(w, "read blog archive", err)
		return
	}
	post := site.ArchivedPost{
		BlogPost: site.BlogPost{
			ID:     id,
			Title:  title,
			Date:   time.Now().UTC().Format(time.RFC3339),
			Tags:   site.SplitTags(r.FormValue("tags")),
			Author: strings.TrimSpace(r.FormValue("author")),
			Quote:  strings.TrimSpace(r.FormValue("quote")),
			Body:   body,
		},
		Dir: site.DirName(id, title),
	}
	dir := filepath.Join("blog", post.Dir)
	if err := os.Mkdir(dir, 0o755); err != nil {
		site.Fail(w, "create post dir", err)
		return
	}
	upload, _, err := r.FormFile("image")
	if err == nil {
		defer upload.Close()
		post.Image = "image.webp"
		if err := site.Convert(r.Context(), upload, filepath.Join(dir, "image.webp"), "2000x2000>"); err != nil {
			site.Fail(w, "convert image", errors.Join(err, os.RemoveAll(dir)))
			return
		}
	} else if !errors.Is(err, http.ErrMissingFile) {
		site.Fail(w, "read upload", errors.Join(err, os.RemoveAll(dir)))
		return
	}
	pages, err := site.Apply(func() error {
		return site.WriteIndex("blog/all.json", archive, post)
	}, func() error {
		return errors.Join(site.WriteFile("blog/all.json", raw), os.RemoveAll(dir))
	})
	if err != nil {
		site.Fail(w, "publish post", err)
		return
	}
	paths := append([]string{dir, "blog/all.json"}, pages...)
	site.Reply(w, http.StatusOK, "done", "written to "+dir+site.Publish(r.Context(), r.FormValue("commit") != "", r.FormValue("push") != "", "post: "+filepath.ToSlash(dir), paths...))
}

// maxImages caps one post's uploads; the request body cap is 64 MiB.
const maxImages = 8

// postShare is the merged gallery and memo uploader. Every image becomes a
// gallery frame; with "memo" checked the text becomes a memo and its frames
// name it, so the build shows them under the memo too. A failed build puts
// both indexes back and removes the new frame dirs.
func postShare(w http.ResponseWriter, r *http.Request) {
	body := strings.TrimSpace(strings.ReplaceAll(r.FormValue("body"), "\r\n", "\n"))
	var uploads []*multipart.FileHeader
	if r.MultipartForm != nil {
		uploads = r.MultipartForm.File["images"]
	}
	asMemo := r.FormValue("memo") != ""
	switch n := utf8.RuneCountInString(body); {
	case n > 1000:
		site.Reply(w, http.StatusBadRequest, "error", "text is up to 1000 characters")
		return
	case len(uploads) > maxImages:
		site.Reply(w, http.StatusBadRequest, "error", fmt.Sprintf("a post holds up to %d images", maxImages))
		return
	case !asMemo && len(uploads) == 0:
		site.Reply(w, http.StatusBadRequest, "error", "a gallery-only post needs an image")
		return
	case n == 0 && len(uploads) == 0:
		site.Reply(w, http.StatusBadRequest, "error", "write something or attach an image")
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)

	var memoRaw, galleryRaw []byte
	var memoIndex, galleryIndex []json.RawMessage
	var memoID, frameID int
	var err error
	if asMemo {
		if memoRaw, memoIndex, memoID, err = site.ReadIndex("memos/index.json"); err != nil {
			site.Fail(w, "read memos", err)
			return
		}
	}
	if len(uploads) > 0 {
		if galleryRaw, galleryIndex, frameID, err = site.ReadIndex("gallery/index.json"); err != nil {
			site.Fail(w, "read gallery index", err)
			return
		}
	}

	caption := site.Plain(body)
	// Captions run to 1000 characters; the directory name only needs a hint.
	slug := caption
	if words := strings.Fields(slug); len(words) > 8 {
		slug = strings.Join(words[:8], " ")
	}
	var dirs []string
	removeDirs := func() error {
		var errs []error
		for _, dir := range dirs {
			errs = append(errs, os.RemoveAll(dir))
		}
		return errors.Join(errs...)
	}
	// Newest first, like the index: the last upload gets the highest id.
	frames := make([]any, len(uploads))
	for k, header := range uploads {
		entry := site.GalleryEntry{
			ID:      frameID + k,
			Dir:     site.DirName(frameID+k, slug),
			Caption: caption,
			Date:    now,
			Tags:    site.SplitTags(r.FormValue("tags")),
			Image:   "image.webp",
			Thumb:   "thumb.webp",
			Memo:    memoID,
		}
		dir := filepath.Join("gallery", entry.Dir)
		if err := os.Mkdir(dir, 0o755); err != nil {
			site.Fail(w, "create gallery dir", errors.Join(err, removeDirs()))
			return
		}
		dirs = append(dirs, dir)
		upload, err := header.Open()
		if err == nil {
			err = site.Convert(r.Context(), upload, filepath.Join(dir, entry.Image), "2000x2000>")
			upload.Close()
		}
		if err == nil {
			var full *os.File
			if full, err = os.Open(filepath.Join(dir, entry.Image)); err == nil {
				err = site.Convert(r.Context(), full, filepath.Join(dir, entry.Thumb), "800x800>")
				full.Close()
			}
		}
		if err != nil {
			site.Fail(w, "convert image", errors.Join(err, removeDirs()))
			return
		}
		frames[len(uploads)-1-k] = entry
	}

	pages, err := site.Apply(func() error {
		if asMemo {
			if err := site.WriteIndex("memos/index.json", memoIndex, site.Memo{ID: memoID, Date: now, Body: body}); err != nil {
				return err
			}
		}
		if len(frames) > 0 {
			return site.WriteIndex("gallery/index.json", galleryIndex, frames...)
		}
		return nil
	}, func() error {
		var errs []error
		if asMemo {
			errs = append(errs, site.WriteFile("memos/index.json", memoRaw))
		}
		if len(frames) > 0 {
			errs = append(errs, site.WriteFile("gallery/index.json", galleryRaw))
		}
		return errors.Join(append(errs, removeDirs())...)
	})
	if err != nil {
		site.Fail(w, "publish", err)
		return
	}
	var paths []string
	var name string
	if asMemo {
		paths = append(paths, "memos/index.json")
		name = fmt.Sprintf("memo: %03d", memoID)
	}
	if len(frames) > 0 {
		paths = append(append(paths, "gallery/index.json"), dirs...)
		name = cmp.Or(name, "post: "+filepath.ToSlash(dirs[0]))
	}
	done := name + " written"
	if len(frames) > 0 {
		done += fmt.Sprintf(" with %d gallery frame(s)", len(frames))
	}
	site.Reply(w, http.StatusOK, "done", done+site.Publish(r.Context(), r.FormValue("commit") != "", r.FormValue("push") != "", name, append(paths, pages...)...))
}

// proxyQA forwards Q&A moderation to the worker so the admin token stays in
// the poster's environment instead of the browser. QA_API points it at
// `wrangler dev` for local testing.
func proxyQA(w http.ResponseWriter, r *http.Request) {
	token := os.Getenv("QA_TOKEN")
	if token == "" {
		site.Reply(w, http.StatusServiceUnavailable, "error", "set QA_TOKEN to the worker's secret and restart the poster")
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, cmp.Or(os.Getenv("QA_API"), "https://api.requiem.moe")+r.URL.Path, r.Body)
	if err != nil {
		site.Fail(w, "build api request", err)
		return
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := qaClient.Do(req)
	if err != nil {
		site.Fail(w, "reach api", err)
		return
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		site.Fail(w, "read api reply", err)
		return
	}
	if res.StatusCode != http.StatusOK {
		site.Reply(w, http.StatusBadGateway, "error", fmt.Sprintf("api answered %d: %s", res.StatusCode, bytes.TrimSpace(body)))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}
