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
		return map[string]any{"Token": token, "Tags": string(tagJSON)}, err
	}))
	mux.HandleFunc("POST /preview", auth(site.Preview))
	mux.HandleFunc("POST /blog", auth(site.Locked(postBlog)))
	mux.HandleFunc("POST /gallery", auth(site.Locked(postGallery)))
	mux.HandleFunc("POST /memo", auth(site.Locked(postMemo)))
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

func postGallery(w http.ResponseWriter, r *http.Request) {
	caption := strings.TrimSpace(r.FormValue("caption"))
	upload, _, err := r.FormFile("image")
	if caption == "" || err != nil {
		site.Reply(w, http.StatusBadRequest, "error", "caption and image are required")
		return
	}
	defer upload.Close()
	raw, index, id, err := site.ReadIndex("gallery/index.json")
	if err != nil {
		site.Fail(w, "read gallery index", err)
		return
	}
	entry := site.GalleryEntry{
		ID:      id,
		Dir:     site.DirName(id, caption),
		Caption: caption,
		Date:    time.Now().UTC().Format(time.RFC3339),
		Tags:    site.SplitTags(r.FormValue("tags")),
		Image:   "image.webp",
		Thumb:   "thumb.webp",
	}
	dir := filepath.Join("gallery", entry.Dir)
	if err := os.Mkdir(dir, 0o755); err != nil {
		site.Fail(w, "create gallery dir", err)
		return
	}
	if err := site.ConvertFrame(r.Context(), upload, dir, site.Frame{Image: entry.Image, Thumb: entry.Thumb}); err != nil {
		site.Fail(w, "convert image", errors.Join(err, os.RemoveAll(dir)))
		return
	}
	pages, err := site.Apply(func() error {
		return site.WriteIndex("gallery/index.json", index, entry)
	}, func() error {
		return errors.Join(site.WriteFile("gallery/index.json", raw), os.RemoveAll(dir))
	})
	if err != nil {
		site.Fail(w, "publish gallery item", err)
		return
	}
	paths := append([]string{dir, "gallery/index.json"}, pages...)
	site.Reply(w, http.StatusOK, "done", "written to "+dir+site.Publish(r.Context(), r.FormValue("commit") != "", r.FormValue("push") != "", "post: "+filepath.ToSlash(dir), paths...))
}

// maxMemoImages caps one memo's uploads; the request body cap is 64 MiB.
const maxMemoImages = 8

// postMemo prepends a memo with up to maxMemoImages pictures. BuildSite fills
// its html, so a failed build puts the old index back instead of leaving a
// memo the homepage cannot show.
func postMemo(w http.ResponseWriter, r *http.Request) {
	body := strings.TrimSpace(strings.ReplaceAll(r.FormValue("body"), "\r\n", "\n"))
	var uploads []*multipart.FileHeader
	if r.MultipartForm != nil {
		uploads = r.MultipartForm.File["images"]
	}
	if n := utf8.RuneCountInString(body); n > 1000 || (n == 0 && len(uploads) == 0) {
		site.Reply(w, http.StatusBadRequest, "error", "a memo is up to 1000 characters, and needs text or an image")
		return
	}
	if len(uploads) > maxMemoImages {
		site.Reply(w, http.StatusBadRequest, "error", fmt.Sprintf("a memo holds up to %d images", maxMemoImages))
		return
	}
	raw, index, id, err := site.ReadIndex("memos/index.json")
	if err != nil {
		site.Fail(w, "read memos", err)
		return
	}
	memo := site.Memo{ID: id, Date: time.Now().UTC().Format(time.RFC3339), Body: body}
	dir := site.MemoDir(id)
	if len(uploads) > 0 {
		if err := os.Mkdir(dir, 0o755); err != nil {
			site.Fail(w, "create memo dir", err)
			return
		}
		for n, header := range uploads {
			frame := site.Frame{Image: fmt.Sprintf("%d.webp", n+1), Thumb: fmt.Sprintf("%d-thumb.webp", n+1)}
			upload, err := header.Open()
			if err == nil {
				err = site.ConvertFrame(r.Context(), upload, dir, frame)
				upload.Close()
			}
			if err != nil {
				site.Fail(w, "convert image", errors.Join(err, os.RemoveAll(dir)))
				return
			}
			memo.Images = append(memo.Images, frame)
		}
	}
	pages, err := site.Apply(func() error {
		return site.WriteIndex("memos/index.json", index, memo)
	}, func() error {
		if len(memo.Images) == 0 {
			return site.WriteFile("memos/index.json", raw)
		}
		return errors.Join(site.WriteFile("memos/index.json", raw), os.RemoveAll(dir))
	})
	if err != nil {
		site.Fail(w, "publish memo", err)
		return
	}
	paths := []string{"memos/index.json"}
	if len(memo.Images) > 0 {
		paths = append(paths, dir)
	}
	name := fmt.Sprintf("memo: %03d", id)
	site.Reply(w, http.StatusOK, "done", name+" written"+site.Publish(r.Context(), r.FormValue("commit") != "", r.FormValue("push") != "", name, append(paths, pages...)...))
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
