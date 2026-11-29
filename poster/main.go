package main

import (
	"bytes"
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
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
	for _, tool := range []string{"magick", "ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			fmt.Fprintln(os.Stderr, tool+" is required: ImageMagick 7 converts images, ffmpeg transcodes video")
			os.Exit(1)
		}
	}
	// Uploads are staged and transcoded under TMPDIR, which is tmpfs by
	// default: keep them on disk in the repo's ignored .tmp.
	tmp, err := filepath.Abs(".tmp")
	if err == nil {
		err = os.MkdirAll(tmp, 0o700)
	}
	if err == nil {
		err = os.Setenv("TMPDIR", tmp)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "prepare .tmp:", err)
		os.Exit(1)
	}

	ln, host, token, err := site.Listen()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	page := template.Must(template.New("ui").Parse(uiHTML))
	auth := site.Auth(host, token, 64<<20, 2*time.Minute)
	share := site.Auth(host, token, 2<<30, 60*time.Minute)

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
		return map[string]any{"Token": token, "Tags": string(tagJSON)}, nil
	}))
	mux.HandleFunc("POST /preview", auth(site.Preview))
	mux.HandleFunc("POST /blog", auth(site.Locked(postBlog)))
	mux.HandleFunc("POST /share", share(postShare))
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
	site.Reply(w, http.StatusOK, "done", "written to "+dir+site.Publish(r.Context(), r.FormValue("commit") != "", r.FormValue("merge") != "", r.FormValue("push") != "", "post: "+filepath.ToSlash(dir), paths...))
}

// maxFiles caps one post's uploads.
const maxFiles = 8

// fetchXPosts fetches the first four X posts body links to into staging, one
// directory per post. One that fails stays a plain link, and the note says so.
func fetchXPosts(ctx context.Context, body, staging string) ([]site.XPost, string) {
	ids := site.XLinks(body)
	var xposts []site.XPost
	failed := 0
	for _, id := range ids[:min(len(ids), 4)] {
		dir := filepath.Join(staging, id)
		if err := os.Mkdir(dir, 0o755); err != nil { // #nosec G301 -- becomes a public site directory
			slog.Error("stage x post", "id", id, "err", err)
			failed++
			continue
		}
		x, err := site.FetchXPost(ctx, id, dir)
		if err != nil {
			slog.Error("fetch x post", "id", id, "err", err)
			failed++
			continue
		}
		xposts = append(xposts, x)
	}
	if failed == 0 {
		return xposts, ""
	}
	return xposts, fmt.Sprintf(" :: %d x post(s) left as links, see the terminal", failed)
}

// postShare publishes a memo when it carries no file and a gallery post when it
// does. Conversion (a transcode can take minutes) runs in a staging dir before
// the site lock is taken, so the writer and blog posts are never blocked on it.
// BuildSite fills the derived fields, so a failed build puts the old index
// back instead of leaving a post the homepage cannot show.
func postShare(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(32 << 20); err != nil && !errors.Is(err, http.ErrNotMultipart) {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			site.Reply(w, http.StatusRequestEntityTooLarge, "error", "upload is over 2 GiB")
			return
		}
		site.Reply(w, http.StatusBadRequest, "error", "could not read the upload")
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	body := strings.TrimSpace(strings.ReplaceAll(r.FormValue("body"), "\r\n", "\n"))
	var uploads []*multipart.FileHeader
	if r.MultipartForm != nil {
		uploads = r.MultipartForm.File["media"]
	}
	switch {
	case utf8.RuneCountInString(body) > 1000:
		site.Reply(w, http.StatusBadRequest, "error", "text is up to 1000 characters")
		return
	case len(uploads) > maxFiles:
		site.Reply(w, http.StatusBadRequest, "error", fmt.Sprintf("a post holds up to %d files", maxFiles))
		return
	case body == "" && len(uploads) == 0:
		site.Reply(w, http.StatusBadRequest, "error", "write something or attach a file")
		return
	}
	commit, merge, push := r.FormValue("commit") != "", r.FormValue("merge") != "", r.FormValue("push") != ""
	date := time.Now().UTC().Format(time.RFC3339)

	if err := os.MkdirAll(".tmp", 0o700); err != nil {
		site.Fail(w, "create staging dir", err)
		return
	}
	staging, err := os.MkdirTemp(".tmp", "share-")
	if err != nil {
		site.Fail(w, "create staging dir", err)
		return
	}
	defer os.RemoveAll(staging)

	if len(uploads) == 0 {
		xposts, note := fetchXPosts(r.Context(), body, staging)
		release, err := site.Lock()
		if err != nil {
			site.Fail(w, "lock site", err)
			return
		}
		defer release()
		raw, index, id, err := site.ReadIndex("memos/index.json")
		if err != nil {
			site.Fail(w, "read memos", err)
			return
		}
		paths := []string{"memos/index.json"}
		pages, err := site.Apply(func() error {
			for _, x := range xposts {
				dst := filepath.Join("memos", "x", x.ID)
				if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil { // #nosec G301 -- a public site directory
					return err
				}
				// A post linked again is refetched; its old copy waits in staging
				// until the memo is written.
				if err := os.Rename(dst, filepath.Join(staging, "old-"+x.ID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return err
				}
				if err := os.Rename(filepath.Join(staging, x.ID), dst); err != nil {
					return err
				}
				paths = append(paths, dst)
			}
			return site.WriteIndex("memos/index.json", index, site.Memo{ID: id, Date: date, Body: body, XPosts: xposts})
		}, func() error {
			errs := []error{site.WriteFile("memos/index.json", raw)}
			for _, x := range xposts {
				dst, old := filepath.Join("memos", "x", x.ID), filepath.Join(staging, "old-"+x.ID)
				if slices.Contains(paths, dst) {
					errs = append(errs, os.RemoveAll(dst))
				}
				if _, err := os.Lstat(old); err == nil {
					errs = append(errs, os.Rename(old, dst))
				}
			}
			return errors.Join(errs...)
		})
		if err != nil {
			site.Fail(w, "publish memo", err)
			return
		}
		name := fmt.Sprintf("memo: %03d", id)
		site.Reply(w, http.StatusOK, "done", name+" written"+note+site.Publish(r.Context(), commit, merge, push, name, append(paths, pages...)...))
		return
	}

	media := make([]site.Media, 0, len(uploads))
	for n, header := range uploads {
		upload, err := header.Open()
		if err != nil {
			site.Fail(w, "read upload", err)
			return
		}
		m, err := site.Ingest(r.Context(), upload, staging, strconv.Itoa(n+1))
		upload.Close()
		var rejected site.Rejected
		if errors.As(err, &rejected) {
			site.Reply(w, http.StatusBadRequest, "error", fmt.Sprintf("file %d: %s", n+1, rejected))
			return
		}
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			site.Reply(w, http.StatusRequestEntityTooLarge, "error", "upload is over 2 GiB")
			return
		}
		if err != nil {
			site.Fail(w, "convert file", err)
			return
		}
		media = append(media, m)
	}

	release, err := site.Lock()
	if err != nil {
		site.Fail(w, "lock site", err)
		return
	}
	defer release()
	raw, index, id, err := site.ReadIndex("gallery/index.json")
	if err != nil {
		site.Fail(w, "read gallery index", err)
		return
	}
	words := strings.Fields(site.Plain(body))
	entry := site.GalleryEntry{
		ID:    id,
		Dir:   site.DirName(id, strings.Join(words[:min(8, len(words))], " ")),
		Date:  date,
		Tags:  site.SplitTags(r.FormValue("tags")),
		Body:  body,
		Media: media,
	}
	dir := filepath.Join("gallery", entry.Dir)
	if err := os.Chmod(staging, 0o755); err != nil { // #nosec G302 -- becomes a public site directory; MkdirTemp makes it 0700
		site.Fail(w, "publish gallery post", err)
		return
	}
	if err := os.Rename(staging, dir); err != nil {
		site.Fail(w, "publish gallery post", err)
		return
	}
	pages, err := site.Apply(func() error {
		return site.WriteIndex("gallery/index.json", index, entry)
	}, func() error {
		return errors.Join(site.WriteFile("gallery/index.json", raw), os.RemoveAll(dir))
	})
	if err != nil {
		site.Fail(w, "publish gallery post", err)
		return
	}
	name := "post: " + filepath.ToSlash(dir)
	site.Reply(w, http.StatusOK, "done", fmt.Sprintf("%s written, %d file(s)%s", name, len(media), site.Publish(r.Context(), commit, merge, push, name, append([]string{dir, "gallery/index.json"}, pages...)...)))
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
