// Package site holds what the poster and the writer share: the data files,
// the static build, the loopback server guard and the git publish step.
package site

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

var (
	slugRe = regexp.MustCompile(`[^a-z0-9]+`)
	dirRe  = regexp.MustCompile(`^[0-9]{3,}-[a-z0-9]+(-[a-z0-9]+)*$`)
)

type BlogEntry struct {
	ID      int      `json:"id"`
	Dir     string   `json:"dir"`
	Title   string   `json:"title"`
	Date    string   `json:"date"`
	Tags    []string `json:"tags"`
	Excerpt string   `json:"excerpt"`
	Image   string   `json:"image"`
}

type BlogPost struct {
	ID     int      `json:"id"`
	Title  string   `json:"title"`
	Date   string   `json:"date"`
	Tags   []string `json:"tags"`
	Author string   `json:"author"`
	Hex    string   `json:"hex,omitempty"`
	Quote  string   `json:"quote"`
	Image  string   `json:"image"`
	Body   string   `json:"body"`
}

// ArchivedPost is one element of blog/all.json, the canonical copy of every
// post: BuildSite derives blog/index.json and each post.json from it.
type ArchivedPost struct {
	BlogPost
	Dir string `json:"dir"`
}

// StoryPost is stories/<dir>/post.json.
type StoryPost struct {
	ID      int      `json:"id"`
	Title   string   `json:"title"`
	Date    string   `json:"date"`
	Updated string   `json:"updated,omitempty"`
	Tags    []string `json:"tags"`
	Author  string   `json:"author"`
	Hex     string   `json:"hex,omitempty"`
	Summary string   `json:"summary"`
	Image   string   `json:"image"`
	Body    string   `json:"body"`
}

// ArchivedStory is one element of stories/all.json, the canonical copy of
// every story.
type ArchivedStory struct {
	StoryPost
	Dir string `json:"dir"`
}

// GalleryEntry is one element of gallery/index.json, the canonical copy of
// every gallery post. Caption, HTML and Videos are derived from Body by
// BuildSite.
type GalleryEntry struct {
	ID      int      `json:"id"`
	Dir     string   `json:"dir"`
	Date    string   `json:"date"`
	Tags    []string `json:"tags"`
	Body    string   `json:"body"`
	Caption string   `json:"caption"`
	HTML    string   `json:"html"`
	Videos  []Video  `json:"videos,omitempty"`
	Media   []Media  `json:"media"`
}

// StoryEntry is one element of stories/index.json.
type StoryEntry struct {
	ID      int      `json:"id"`
	Dir     string   `json:"dir"`
	Title   string   `json:"title"`
	Date    string   `json:"date"`
	Tags    []string `json:"tags"`
	Summary string   `json:"summary"`
	Words   int      `json:"words"`
	Image   string   `json:"image"`
}

// Memo is one element of memos/index.json. HTML and Videos are derived from
// Body and XPosts by BuildSite, so hand edits only need to touch Body.
// XPosts is fetched by the poster and is not derived.
type Memo struct {
	ID     int     `json:"id"`
	Date   string  `json:"date"`
	Body   string  `json:"body"`
	XPosts []XPost `json:"xposts,omitempty"`
	HTML   string  `json:"html"`
	Videos []Video `json:"videos,omitempty"`
}

// Video is a YouTube video or playlist a body links to. Exactly one of ID and
// List is set, each checked against its alphabet because the frontend puts
// them into thumbnail and embed URLs.
type Video struct {
	ID    string `json:"id,omitempty"`
	List  string `json:"list,omitempty"`
	Start int    `json:"start,omitempty"`
}

// ValidDir reports whether dir has the shape DirName produces. Dirs are joined
// under blog/ or stories/ and removed on unpublish, so "." or ".." from a hand
// edited index must never get that far.
func ValidDir(dir string) bool {
	return dirRe.MatchString(dir)
}

// ReadIndex returns a data file's bytes, for rollback, its entries and the
// next free id. Entries stay raw so fields the binaries do not know about
// survive a rewrite.
func ReadIndex(path string) ([]byte, []json.RawMessage, int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, 0, err
	}
	var entries []json.RawMessage
	var ids []struct {
		ID int `json:"id"`
	}
	if err := errors.Join(json.Unmarshal(raw, &entries), json.Unmarshal(raw, &ids)); err != nil {
		return nil, nil, 0, fmt.Errorf("%s: %w", path, err)
	}
	// null and [null] decode cleanly but would be written back as entries.
	if entries == nil {
		return nil, nil, 0, fmt.Errorf("%s: expected a JSON array", path)
	}
	next := 1
	for n, e := range entries {
		if !bytes.HasPrefix(bytes.TrimSpace(e), []byte("{")) {
			return nil, nil, 0, fmt.Errorf("%s: entry %d is not an object", path, n)
		}
		next = max(next, ids[n].ID+1)
	}
	return raw, entries, next, nil
}

// WriteIndex writes fresh (newest first) ahead of the existing entries.
func WriteIndex(path string, entries []json.RawMessage, fresh ...any) error {
	all := slices.Clone(fresh)
	for _, e := range entries {
		all = append(all, e)
	}
	return WriteJSON(path, all)
}

func WriteJSON(path string, v any) error {
	raw, err := encodeJSON(v)
	if err != nil {
		return err
	}
	return WriteFile(path, raw)
}

// encodeJSON skips HTML escaping so &, < and > stay readable in the data
// files.
func encodeJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// WriteFile replaces path atomically through a sibling temporary file.
func WriteFile(path string, data []byte) error {
	tmp := path + ".tmp"
	file, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("create %s: %w", tmp, err)
	}
	defer func() {
		if err := os.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Error("remove temporary file", "path", tmp, "err", err)
		}
	}()
	_, err = file.Write(data)
	if err := errors.Join(err, file.Close()); err != nil {
		return fmt.Errorf("write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return nil
}

func DirName(id int, title string) string {
	slug := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if slug == "" {
		slug = "untitled"
	}
	return fmt.Sprintf("%03d-%s", id, slug)
}

func SplitTags(s string) []string {
	tags := []string{}
	for t := range strings.SplitSeq(s, ",") {
		if t = strings.TrimSpace(t); t != "" {
			tags = append(tags, t)
		}
	}
	return tags
}

func Reply(w http.ResponseWriter, status int, key, value string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{key: value})
}

func Fail(w http.ResponseWriter, stage string, err error) {
	slog.Error(stage, "err", err)
	Reply(w, http.StatusInternalServerError, "error", stage+" failed, see the terminal")
}

// Publish runs the git steps the author ticked. The content is already on
// disk, so a git failure is reported in the returned status text instead of
// failing the request.
func Publish(ctx context.Context, commit, merge, push bool, message string, paths ...string) string {
	status := ""
	if commit {
		paths = slices.Compact(slices.Sorted(slices.Values(paths)))
		// An unpublished story's directory is gone: git still needs it when it
		// was tracked, and rejects the whole pathspec when it never was.
		staged := make([]string, 0, len(paths))
		for _, p := range paths {
			if _, err := os.Lstat(p); err == nil {
				staged = append(staged, p)
				continue
			}
			if out, err := git(ctx, "ls-files", "--", p); err == nil && len(out) > 0 {
				staged = append(staged, p)
			}
		}
		_, err := git(ctx, append([]string{"add", "--"}, staged...)...)
		if err == nil {
			_, err = git(ctx, append([]string{"commit", "-m", message, "--"}, staged...)...)
		}
		if err != nil {
			slog.Error("git commit", "err", err)
			return " :: commit failed, see the terminal"
		}
		status = " :: committed"
	}
	refs := []string{"HEAD"}
	if merge {
		merged, err := mergeMain(ctx)
		if err != nil {
			slog.Error("git merge to main", "err", err)
			return status + " :: merge to main failed, see the terminal"
		}
		if merged {
			status += " :: merged to main"
			refs = append(refs, "main")
		}
	}
	if !push {
		return status
	}
	if _, err := git(ctx, append([]string{"push", "--atomic", "-u", "origin"}, refs...)...); err != nil {
		slog.Error("git push", "err", err)
		return status + " :: push failed, see the terminal"
	}
	return status + " :: pushed"
}

// mergeMain brings main up to HEAD without checking it out, so the poster's
// working tree never switches branches under it. A fast-forward moves the ref;
// when main has moved on, the merge commit is built from trees and HEAD
// fast-forwards onto it so the branch carries main's commits too. It reports
// false when HEAD is already main.
func mergeMain(ctx context.Context) (bool, error) {
	branch, err := git(ctx, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return false, err
	}
	name := string(bytes.TrimSpace(branch))
	if name == "main" {
		return false, nil
	}
	// Ours to update only as a fast-forward; a diverged local main is refused here.
	if _, err := git(ctx, "fetch", "origin", "main:main"); err != nil {
		return false, err
	}
	if _, err := git(ctx, "merge-base", "--is-ancestor", "main", "HEAD"); err == nil {
		_, err = git(ctx, "update-ref", "refs/heads/main", "HEAD")
		return err == nil, err
	}
	tree, err := git(ctx, "merge-tree", "--write-tree", "main", "HEAD")
	if err != nil {
		return false, err
	}
	commit, err := git(ctx, "commit-tree", string(bytes.TrimSpace(tree)), "-p", "main", "-p", "HEAD", "-m", "Merge branch '"+name+"'")
	if err != nil {
		return false, err
	}
	sha := string(bytes.TrimSpace(commit))
	if _, err := git(ctx, "merge", "--ff-only", sha); err != nil {
		return false, err
	}
	_, err = git(ctx, "update-ref", "refs/heads/main", sha)
	return err == nil, err
}

func git(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	// Without a terminal a credential or passphrase prompt would hang until the deadline.
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("git %s: %w: %s", args[0], err, bytes.TrimSpace(out))
	}
	return out, nil
}

// Auth wraps every API route. A page on any origin can send requests to a
// loopback port, so each one needs the per-run token in a custom header and
// the Host must be ours (DNS rebinding).
// limit caps the request body and timeout the whole request.
func Auth(host, token string, limit int64, timeout time.Duration) func(http.HandlerFunc) http.HandlerFunc {
	return func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Host != host || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Poster-Token")), []byte(token)) != 1 {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			ctx, cancel := context.WithTimeout(r.Context(), timeout)
			defer cancel()
			next(w, r.WithContext(ctx))
		}
	}
}

var writes sync.Mutex

// Locked wraps every writing route, inside Auth. Index read-modify-write, the
// build outputs and git's staging area are shared by every writing route and
// by the other binary: the mutex orders this process, the flock orders the
// poster against the writer. Reads stay outside it so a slow one cannot stall
// the other app's writes.
func Locked(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		release, err := Lock()
		if err != nil {
			Fail(w, "lock site", err)
			return
		}
		defer release()
		next(w, r)
	}
}

// Lock takes the in-process mutex and then the cross-process lock, for a
// handler that must do slow work before it writes. release must be called once.
func Lock() (release func(), err error) {
	writes.Lock()
	lock, err := LockSite()
	if err != nil {
		writes.Unlock()
		return nil, err
	}
	return func() {
		lock.Close()
		writes.Unlock()
	}, nil
}

// Apply runs change and then BuildSite. If either fails it runs undo and
// rebuilds from the restored data, because a failed build may already have
// written outputs that link what was undone.
func Apply(change, undo func() error) ([]string, error) {
	err := change()
	if err == nil {
		var pages []string
		if pages, err = BuildSite(); err == nil {
			return pages, nil
		}
	}
	err = errors.Join(err, undo())
	_, rebuildErr := BuildSite()
	return nil, errors.Join(err, rebuildErr)
}

// UI serves an app's page. default-src does not cover framing: any site could
// frame the UI and click it into publishing or deleting.
func UI(page *template.Template, host string, data func() (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Host != host {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		v, err := data()
		if err != nil {
			Fail(w, "render ui", err)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' blob: https://i.ytimg.com; media-src 'self' blob:; frame-src 'self' https://www.youtube-nocookie.com; frame-ancestors 'none'")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Cache-Control", "no-store")
		if err := page.Execute(w, v); err != nil {
			slog.Error("render ui", "err", err)
		}
	}
}

// Preview renders a body with the build's own pipeline, so the editors show
// what will ship and count words the way the published page does.
func Preview(w http.ResponseWriter, r *http.Request) {
	var in struct{ Body string }
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		Reply(w, http.StatusBadRequest, "error", "expected {\"body\": ...} as JSON")
		return
	}
	body, videos, err := render(in.Body)
	if err != nil {
		Fail(w, "render preview", err)
		return
	}
	videos = append([]Video{}, videos...)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{"html": string(body), "words": len(strings.Fields(plain(body))), "videos": videos})
}

// LockSite takes the cross-process site lock that orders the poster, the
// writer and `-build`; closing the file releases it.
func LockSite() (*os.File, error) {
	lock, err := os.OpenFile(".site.lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		lock.Close()
		return nil, err
	}
	return lock, nil
}

// Listen opens a loopback port and returns it with its host:port and a fresh
// per-run token for Guard.
func Listen() (net.Listener, string, string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", "", err
	}
	secret := make([]byte, 32)
	_, _ = rand.Read(secret)
	return ln, ln.Addr().String(), hex.EncodeToString(secret), nil
}

// Serve prints the app's URL, opens it in a browser and serves until
// SIGINT or SIGTERM.
func Serve(ln net.Listener, h http.Handler) error {
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	url := "http://" + ln.Addr().String() + "/"
	fmt.Println(url)
	_ = exec.Command("xdg-open", url).Start()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Mount serves the deployable site under /site/ and the shared scripts under
// /assets/. The homepage fetches its indexes, which browsers refuse on
// file://, so both apps serve it for local viewing.
func Mount(mux *http.ServeMux) {
	mux.Handle("GET /assets/", http.FileServer(http.Dir(".")))
	files := http.StripPrefix("/site", http.FileServer(http.Dir(".")))
	for _, dir := range []string{"assets", "blog", "gallery", "stories", "memos", "themes"} {
		mux.Handle("GET /site/"+dir+"/", files)
	}
	mux.HandleFunc("GET /site/{$}", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, "index.html")
	})
	for _, file := range []string{"shrine.html", "feed.xml", "stories.xml", "sitemap.xml", "llms.txt"} {
		mux.Handle("GET /site/"+file, files)
	}
}
