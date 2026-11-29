package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"neocities/internal/site"
)

const testArchive = `[
  {"id":2,"dir":"002-newer","title":"newer","date":"2026-01-02T00:00:00Z","tags":["old"],"author":"writer","hex":"old-hex","quote":"old quote","image":"image.webp","body":"# Full older body\n\n<&>","future":{"n":9007199254740993,"values":[null,true]}},
  {"id":7,"dir":"007-older","title":"older","date":"2026-01-01T00:00:00Z","tags":[],"author":"","hex":"older-hex","quote":"","image":"","body":"other full body"}
]
`

func TestPostBlogPrependsFullArchive(t *testing.T) {
	for _, tc := range []struct {
		name    string
		archive string
		firstID int
	}{
		{"empty", "[]\n", 1},
		{"existing", testArchive, 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if err := os.Mkdir("blog", 0o755); err != nil {
				t.Fatal(err)
			}
			testWrite(t, "blog/all.json", tc.archive)
			testPostDirs(t)
			for n, title := range []string{"First <&> 雪", "Second post"} {
				oldArchive := testReadJSON[[]json.RawMessage](t, "blog/all.json")
				body := "# Heading <&> 雪\n\n" + strings.Repeat("**full markdown** ", 40) + "\n[link](https://example.com/)"
				res := httptest.NewRecorder()
				postBlog(res, blogRequest(t, map[string]string{
					"title": "  " + title + "  ", "body": strings.ReplaceAll(body, "\n", "\r\n") + "\r\n \t",
					"tags": "Tech, 雪, , Life", "author": " Writer ", "quote": " quoted <&> ",
				}))
				if res.Code != http.StatusOK {
					t.Fatalf("POST /blog: %d %s", res.Code, res.Body.String())
				}
				archive := testReadJSON[[]json.RawMessage](t, "blog/all.json")
				if len(archive) != len(oldArchive)+1 {
					t.Fatalf("archive length = %d, want %d", len(archive), len(oldArchive)+1)
				}
				for i := range oldArchive {
					testEqualJSON(t, archive[i+1], oldArchive[i])
				}
				var archived map[string]json.RawMessage
				if err := json.Unmarshal(archive[0], &archived); err != nil {
					t.Fatal(err)
				}
				dir := site.DirName(tc.firstID+n, title)
				want := map[string]any{"id": tc.firstID + n, "dir": dir, "title": title, "tags": []string{"Tech", "雪", "Life"}, "author": "Writer", "quote": "quoted <&>", "body": body, "image": ""}
				if len(archived) != len(want)+1 {
					t.Fatalf("archive fields = %d, want %d: %v", len(archived), len(want)+1, archived)
				}
				for key, value := range want {
					raw, err := json.Marshal(value)
					if err != nil {
						t.Fatal(err)
					}
					testEqualJSON(t, archived[key], raw)
				}
				var date string
				if err := json.Unmarshal(archived["date"], &date); err != nil {
					t.Fatal(err)
				}
				if _, err := time.Parse(time.RFC3339, date); err != nil {
					t.Fatal(err)
				}
				index := testReadJSON[[]site.BlogEntry](t, "blog/index.json")
				if len(index) != len(archive) || index[0].ID != tc.firstID+n || index[0].Dir != dir || index[0].Title != title || index[0].Date != date ||
					!strings.HasPrefix(index[0].Excerpt, "Heading <&> 雪 full markdown full") || !strings.HasSuffix(index[0].Excerpt, "...") || len(index[0].Excerpt) > 223 {
					t.Fatalf("unexpected index entry: %+v", index[0])
				}
				testArchiveMatchesPosts(t, "blog")
			}
		})
	}
}

func TestPostBlogRejectsInvalidArchive(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"missing", ""},
		{"truncated", "[{"},
		{"object", "{}"},
		{"null", "null"},
		{"null entry", "[null]"},
		{"array entry", "[[]]"},
		{"number entry", "[1]"},
		{"string entry", `["post"]`},
		{"trailing data", "[] {}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if err := os.Mkdir("blog", 0o755); err != nil {
				t.Fatal(err)
			}
			if tc.raw != "" {
				testWrite(t, "blog/all.json", tc.raw)
			}
			before := testTree(t, "blog")
			res := httptest.NewRecorder()
			postBlog(res, blogRequest(t, map[string]string{"title": "Invalid archive", "body": "body", "commit": "on"}))
			if res.Code != http.StatusInternalServerError {
				t.Errorf("POST /blog: %d %s", res.Code, res.Body.String())
			}
			if after := testTree(t, "blog"); !reflect.DeepEqual(after, before) {
				t.Errorf("failed request mutated blog: got %v, want %v", after, before)
			}
			if strings.Contains(res.Body.String(), tc.raw) && tc.raw != "" {
				t.Errorf("response leaked archive content: %s", res.Body.String())
			}
		})
	}
}

// A failure writing the archive, or any build output, must leave the whole
// site as it was: the rebuild after the undo puts back what the failed build
// already wrote.
func TestPostBlogWriteFailureRollsBack(t *testing.T) {
	for _, blocked := range []string{"blog/all.json.tmp", "blog/index.json.tmp", "feed.xml.tmp"} {
		t.Run(blocked, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if err := os.Mkdir("blog", 0o755); err != nil {
				t.Fatal(err)
			}
			testWrite(t, "blog/all.json", testArchive)
			testPostDirs(t)
			if _, err := site.BuildSite(); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(blocked, 0o755); err != nil {
				t.Fatal(err)
			}
			testWrite(t, filepath.Join(blocked, "keep"), "existing file")
			before := testTree(t, ".")
			res := httptest.NewRecorder()
			postBlog(res, blogRequest(t, map[string]string{"title": "Write failure", "body": "full body", "commit": "on"}))
			if res.Code != http.StatusInternalServerError {
				t.Errorf("POST /blog: %d %s", res.Code, res.Body.String())
			}
			if after := testTree(t, "."); !reflect.DeepEqual(after, before) {
				for path, raw := range after {
					if before[path] != raw {
						t.Errorf("failed post left %s changed", path)
					}
				}
				t.Errorf("failed write did not restore original files")
			}
		})
	}
}

func TestPostBlogCommitCheckbox(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("git unavailable: %v", err)
	}
	for _, commit := range []bool{false, true} {
		name := "unchecked"
		if commit {
			name = "checked"
		}
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			testGit(t, "init", "--quiet")
			for _, identity := range []string{"GIT_AUTHOR_IDENT", "GIT_COMMITTER_IDENT"} {
				if out, err := exec.CommandContext(t.Context(), "git", "var", identity).CombinedOutput(); err != nil {
					t.Skipf("inherited git identity unavailable: %v: %s", err, out)
				}
			}
			if err := os.Mkdir("blog", 0o755); err != nil {
				t.Fatal(err)
			}
			testWrite(t, "blog/all.json", testArchive)
			testPostDirs(t)
			testWrite(t, "unrelated.txt", "original\n")
			testGit(t, "add", "--", "blog", "unrelated.txt")
			testGit(t, "commit", "-m", "test: seed poster repository")
			before := testGit(t, "rev-parse", "HEAD")
			testWrite(t, "unrelated.txt", "staged change\n")
			testGit(t, "add", "--", "unrelated.txt")
			testWrite(t, "unrelated.txt", "unstaged change\n")
			staged := testGit(t, "diff", "--cached", "--", "unrelated.txt")
			fields := map[string]string{"title": "Git post", "body": "# Full git post\n\nbody"}
			if commit {
				fields["commit"] = "on"
			}
			res := httptest.NewRecorder()
			postBlog(res, blogRequest(t, fields))
			if res.Code != http.StatusOK || strings.Contains(res.Body.String(), "failed") {
				t.Fatalf("POST /blog: %d %s", res.Code, res.Body.String())
			}
			if got := testGit(t, "diff", "--cached", "--", "unrelated.txt"); got != staged {
				t.Error("unrelated staged changes were modified")
			}
			if got, err := os.ReadFile("unrelated.txt"); err != nil || string(got) != "unstaged change\n" {
				t.Fatalf("unrelated working tree changed: %q, %v", got, err)
			}
			if !commit {
				if got := testGit(t, "rev-parse", "HEAD"); got != before {
					t.Error("unchecked commit created a commit")
				}
				if got := testGit(t, "diff", "--cached", "--name-only"); got != "unrelated.txt\n" {
					t.Errorf("unchecked commit staged files: %s", got)
				}
				if strings.Contains(res.Body.String(), "::") {
					t.Errorf("unchecked commit ran git: %s", res.Body.String())
				}
				return
			}
			if got := testGit(t, "log", "-1", "--format=%s"); got != "post: blog/008-git-post\n" {
				t.Errorf("commit subject = %q", got)
			}
			paths := "blog/002-newer/index.html\nblog/002-newer/post.json\nblog/007-older/index.html\nblog/007-older/post.json\nblog/008-git-post/index.html\nblog/008-git-post/post.json\nblog/all.json\nblog/index.html\nblog/index.json\nfeed.xml\nllms.txt\nsitemap.xml\nstories.xml\nstories/index.html\n"
			if got := testGit(t, "diff-tree", "--no-commit-id", "--name-only", "-r", "HEAD"); got != paths {
				t.Errorf("committed paths = %q, want %q", got, paths)
			}
			for _, path := range strings.Fields(paths) {
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if got := testGit(t, "show", "HEAD:"+path); got != string(raw) {
					t.Errorf("commit did not include current %s", path)
				}
			}
			if got := testGit(t, "status", "--porcelain", "--", "blog"); got != "" {
				t.Errorf("uncommitted blog files: %s", got)
			}
		})
	}
}

func TestPostBlogPublishWithoutCommit(t *testing.T) {
	for _, tc := range []struct{ name, push, status string }{
		{"no git", "", "written to blog/001-no-commit"},
		{"push only", "on", "written to blog/001-no-commit :: push failed, see the terminal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			t.Setenv("PATH", t.TempDir())
			if err := os.Mkdir("blog", 0o755); err != nil {
				t.Fatal(err)
			}
			testWrite(t, "blog/all.json", "[]\n")
			testPostDirs(t)
			res := httptest.NewRecorder()
			postBlog(res, blogRequest(t, map[string]string{"title": "No commit", "body": "body", "push": tc.push}))
			var reply map[string]string
			if err := json.Unmarshal(res.Body.Bytes(), &reply); err != nil {
				t.Fatal(err)
			}
			if res.Code != http.StatusOK || reply["done"] != tc.status {
				t.Fatalf("publish status = %d %s, want %q", res.Code, res.Body.String(), tc.status)
			}
		})
	}
}

func TestPostBlogConcurrentRequests(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("blog", 0o755); err != nil {
		t.Fatal(err)
	}
	testWrite(t, "blog/all.json", "[]\n")
	testPostDirs(t)
	handler := site.Auth("example.com", "test-token", 64<<20, 2*time.Minute)(site.Locked(postBlog))
	const count = 12
	responses := make([]*httptest.ResponseRecorder, count)
	start := make(chan struct{})
	var workers sync.WaitGroup
	for n := range count {
		responses[n] = httptest.NewRecorder()
		req := blogRequest(t, map[string]string{"title": fmt.Sprintf("Concurrent %d", n), "body": "full body"})
		req.Header.Set("X-Poster-Token", "test-token")
		workers.Go(func() {
			<-start
			handler(responses[n], req)
		})
	}
	close(start)
	workers.Wait()
	for _, res := range responses {
		if res.Code != http.StatusOK {
			t.Errorf("concurrent POST /blog: %d %s", res.Code, res.Body.String())
		}
	}
	index := testReadJSON[[]site.BlogEntry](t, "blog/index.json")
	if len(index) != count {
		t.Fatalf("index entries = %d, want %d", len(index), count)
	}
	for n, entry := range index {
		if entry.ID != count-n {
			t.Errorf("index[%d].ID = %d, want %d", n, entry.ID, count-n)
		}
	}
	testArchiveMatchesPosts(t, "blog")
}

func TestPostImageMetadata(t *testing.T) {
	if _, err := exec.LookPath("magick"); err != nil {
		t.Skipf("ImageMagick unavailable: %v", err)
	}
	t.Chdir(t.TempDir())
	if err := os.Mkdir("blog", 0o755); err != nil {
		t.Fatal(err)
	}
	testWrite(t, "blog/all.json", "[]\n")
	testPostDirs(t)
	var upload bytes.Buffer
	if err := png.Encode(&upload, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	postBlog(res, blogRequest(t, map[string]string{"title": "Image post", "body": "image body"}, upload.Bytes()))
	if res.Code != http.StatusOK {
		t.Fatalf("POST /blog: %d %s", res.Code, res.Body.String())
	}
	post := testReadJSON[map[string]json.RawMessage](t, "blog/001-image-post/post.json")
	testEqualJSON(t, post["image"], []byte(`"image.webp"`))
	testArchiveMatchesPosts(t, "blog")
	raw, err := os.ReadFile("blog/001-image-post/image.webp")
	if err != nil || len(raw) < 12 || string(raw[:4]) != "RIFF" || string(raw[8:12]) != "WEBP" {
		t.Errorf("invalid generated webp: %v", err)
	}
}

func TestPosterGuardRejectsUnauthorizedWrites(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("blog", 0o755); err != nil {
		t.Fatal(err)
	}
	testWrite(t, "blog/all.json", testArchive)
	before := testTree(t, "blog")
	handler := site.Auth("example.com", "test-token", 64<<20, 2*time.Minute)(site.Locked(postBlog))
	for _, tc := range []struct{ host, token string }{
		{"attacker.example", "test-token"},
		{"example.com", "wrong-token"},
		{"example.com", ""},
	} {
		req := blogRequest(t, map[string]string{"title": "Unauthorized", "body": "body"})
		req.Host = tc.host
		req.Header.Set("X-Poster-Token", tc.token)
		res := httptest.NewRecorder()
		handler(res, req)
		if res.Code != http.StatusForbidden {
			t.Errorf("unauthorized request: %d %s", res.Code, res.Body.String())
		}
	}
	if after := testTree(t, "blog"); !reflect.DeepEqual(after, before) {
		t.Error("unauthorized request changed the blog")
	}
}

func TestProxyQA(t *testing.T) {
	var got struct{ method, path, auth, body string }
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got.method, got.path, got.auth, got.body = r.Method, r.URL.Path, r.Header.Get("Authorization"), string(body)
		if r.URL.Path == "/qa/9" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		fmt.Fprint(w, `{"done":"answered"}`)
	}))
	defer api.Close()
	t.Setenv("QA_API", api.URL)

	t.Setenv("QA_TOKEN", "")
	res := httptest.NewRecorder()
	proxyQA(res, httptest.NewRequest("GET", "/qa/inbox", nil))
	if res.Code != http.StatusServiceUnavailable || got.method != "" {
		t.Fatalf("without a token: %d %s, api saw %q", res.Code, res.Body.String(), got.method)
	}

	t.Setenv("QA_TOKEN", "secret")
	res = httptest.NewRecorder()
	proxyQA(res, httptest.NewRequest("PUT", "/qa/3", strings.NewReader(`{"answer":"hi"}`)))
	if res.Code != http.StatusOK || res.Body.String() != `{"done":"answered"}` {
		t.Errorf("answer: %d %s", res.Code, res.Body.String())
	}
	if got.method != "PUT" || got.path != "/qa/3" || got.auth != "Bearer secret" || got.body != `{"answer":"hi"}` {
		t.Errorf("api saw %+v", got)
	}

	res = httptest.NewRecorder()
	proxyQA(res, httptest.NewRequest("DELETE", "/qa/9", nil))
	var out map[string]string
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || res.Code != http.StatusBadGateway || out["error"] != "api answered 404: not found" {
		t.Errorf("api error: %d %s", res.Code, res.Body.String())
	}
}

func TestRepositoryBlogArchive(t *testing.T) {
	testArchiveMatchesPosts(t, "../blog")
}

func testArchiveMatchesPosts(t *testing.T, root string) {
	t.Helper()
	index := testReadJSON[[]site.BlogEntry](t, filepath.Join(root, "index.json"))
	archive := testReadJSON[[]map[string]json.RawMessage](t, filepath.Join(root, "all.json"))
	paths, err := filepath.Glob(filepath.Join(root, "*", "post.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(archive) != len(index) || len(archive) != len(paths) {
		t.Fatalf("archive/index/post counts = %d/%d/%d", len(archive), len(index), len(paths))
	}
	seen := map[string]bool{}
	for n, entry := range index {
		if entry.Dir == "" || filepath.Base(entry.Dir) != entry.Dir || !filepath.IsLocal(entry.Dir) || seen[entry.Dir] {
			t.Fatalf("invalid or duplicate post directory %q", entry.Dir)
		}
		seen[entry.Dir] = true
		// post.json is derived from all.json, so it carries every known field
		// the archive has; fields a newer schema added stay only in all.json,
		// and an empty hex is omitted.
		post := testReadJSON[map[string]json.RawMessage](t, filepath.Join(root, entry.Dir, "post.json"))
		post["dir"], _ = json.Marshal(entry.Dir)
		for key, raw := range archive[n] {
			if _, ok := post[key]; !ok && key != "future" && !(key == "hex" && string(raw) == `""`) {
				t.Errorf("archive[%d].%s is missing from post.json", n, key)
			}
		}
		if _, ok := archive[n]["excerpt"]; ok {
			t.Errorf("archive[%d] has an excerpt", n)
		}
		for key, raw := range post {
			testEqualJSON(t, archive[n][key], raw)
		}
	}
	t.Logf("verified %d complete posts in index order", len(archive))
}

func testGit(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}

func testTree(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			files[path] = "<directory>"
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[path] = string(raw)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func blogRequest(t *testing.T, fields map[string]string, images ...[]byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for name, value := range fields {
		if err := form.WriteField(name, value); err != nil {
			t.Fatal(err)
		}
	}
	for _, image := range images {
		part, err := form.CreateFormFile("image", "upload.png")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(image); err != nil {
			t.Fatal(err)
		}
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/blog", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	return req
}

// testPostDirs creates the directories of the posts in testArchive and the
// empty story, gallery and memo files, which a real site always has and the page
// build reads and writes into.
func testPostDirs(t *testing.T) {
	t.Helper()
	for _, dir := range []string{"blog/002-newer", "blog/007-older", "stories", "gallery", "memos"} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	testWrite(t, "stories/index.json", "[]\n")
	testWrite(t, "stories/all.json", "[]\n")
	testWrite(t, "gallery/index.json", "[]\n")
	testWrite(t, "memos/index.json", "[]\n")
}

func testWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func testReadJSON[T any](t *testing.T, path string) T {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func testEqualJSON(t *testing.T, got, want []byte) {
	t.Helper()
	var values [2]any
	for i, raw := range [][]byte{got, want} {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&values[i]); err != nil {
			t.Fatalf("decode JSON %q: %v", raw, err)
		}
	}
	if !reflect.DeepEqual(values[0], values[1]) {
		t.Errorf("JSON = %s, want %s", got, want)
	}
}

func TestPostMemo_Validation(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"empty", "", http.StatusBadRequest},
		{"whitespace", " \r\n\t ", http.StatusBadRequest},
		{"one", "x", http.StatusOK},
		{"at limit", strings.Repeat("a", 1000), http.StatusOK},
		{"at limit multibyte", strings.Repeat("雪", 1000), http.StatusOK},
		{"at limit after trim", "  " + strings.Repeat("a", 1000) + "\n\n", http.StatusOK},
		{"over limit", strings.Repeat("a", 1001), http.StatusBadRequest},
		{"over limit multibyte", strings.Repeat("雪", 1001), http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if err := os.Mkdir("blog", 0o755); err != nil {
				t.Fatal(err)
			}
			testWrite(t, "blog/all.json", "[]\n")
			testPostDirs(t)
			res := httptest.NewRecorder()
			postShare(res, blogRequest(t, map[string]string{"body": tc.body}))
			if res.Code != tc.want {
				t.Fatalf("POST /memo: %d %s, want %d", res.Code, res.Body.String(), tc.want)
			}
			memos := testReadJSON[[]site.Memo](t, "memos/index.json")
			if tc.want != http.StatusOK {
				if len(memos) != 0 {
					t.Errorf("rejected memo was stored: %+v", memos)
				}
				return
			}
			if len(memos) != 1 || memos[0].Body != strings.TrimSpace(tc.body) {
				t.Errorf("memos = %+v", memos)
			}
		})
	}
}

type shareFile struct {
	name string
	data []byte
}

func shareRequest(t *testing.T, fields map[string]string, files ...shareFile) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	form := multipart.NewWriter(&buf)
	for name, value := range fields {
		if err := form.WriteField(name, value); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range files {
		part, err := form.CreateFormFile("media", f.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(f.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/share", &buf)
	req.Header.Set("Content-Type", form.FormDataContentType())
	return req
}

func testPNG(t *testing.T) shareFile {
	t.Helper()
	var pic bytes.Buffer
	if err := png.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return shareFile{"pic.png", pic.Bytes()}
}

func testMP4(t *testing.T) shareFile {
	t.Helper()
	path := filepath.Join(t.TempDir(), "clip.mp4")
	if out, err := exec.CommandContext(t.Context(), "ffmpeg", "-nostdin", "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=64x48:rate=10", "-t", "1", "-c:v", "mpeg4", path).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v: %s", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return shareFile{"clip.mp4", data}
}

func needMediaTools(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"magick", "ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s unavailable: %v", tool, err)
		}
	}
}

func testSiteRoot(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	if err := os.Mkdir("blog", 0o755); err != nil {
		t.Fatal(err)
	}
	testWrite(t, "blog/all.json", "[]\n")
	testPostDirs(t)
}

func testStagingEmpty(t *testing.T) {
	t.Helper()
	if entries, err := os.ReadDir(".tmp"); err != nil || len(entries) != 0 {
		t.Errorf(".tmp = %v, %v; want it empty", entries, err)
	}
}

func TestPostShare_FilesMakeOneGalleryPostAndNoMemo(t *testing.T) {
	needMediaTools(t)
	testSiteRoot(t)
	res := httptest.NewRecorder()
	postShare(res, shareRequest(t, map[string]string{"body": "snow day with **two** files and more words than eight", "tags": "snow, day"}, testPNG(t), testMP4(t)))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "post: gallery/001-snow-day-with-two-files-and-more-words written, 2 file(s)") {
		t.Fatalf("POST /share: %d %s", res.Code, res.Body.String())
	}
	entries := testReadJSON[[]site.GalleryEntry](t, "gallery/index.json")
	if len(entries) != 1 {
		t.Fatalf("gallery = %+v", entries)
	}
	e := entries[0]
	if e.ID != 1 || e.Dir != "001-snow-day-with-two-files-and-more-words" || e.Body != "snow day with **two** files and more words than eight" || e.Caption != "snow day with two files and more words than eight" ||
		!reflect.DeepEqual(e.Tags, []string{"snow", "day"}) || len(e.Media) != 2 || e.Media[0].Kind != "image" || e.Media[1].Kind != "video" || e.Media[1].Src != "2.webm" {
		t.Errorf("entry = %+v", e)
	}
	for _, name := range []string{"1.webp", "1-thumb.webp", "2.webm", "2-thumb.webp", "2-poster.webp", "post.json"} {
		if _, err := os.Stat(filepath.Join("gallery", e.Dir, name)); err != nil {
			t.Errorf("gallery/%s/%s: %v", e.Dir, name, err)
		}
	}
	if raw, err := os.ReadFile("memos/index.json"); err != nil || strings.TrimSpace(string(raw)) != "[]" {
		t.Errorf("a gallery post made a memo: %s %v", raw, err)
	}
	testStagingEmpty(t)
}

func TestPostShare_TextOnlyMakesAMemoAndNoGalleryPost(t *testing.T) {
	testSiteRoot(t)
	res := httptest.NewRecorder()
	postShare(res, shareRequest(t, map[string]string{"body": "just words"}))
	if res.Code != http.StatusOK {
		t.Fatalf("POST /share: %d %s", res.Code, res.Body.String())
	}
	if memos := testReadJSON[[]site.Memo](t, "memos/index.json"); len(memos) != 1 || memos[0].Body != "just words" {
		t.Errorf("memos = %+v", memos)
	}
	if raw, err := os.ReadFile("gallery/index.json"); err != nil || strings.TrimSpace(string(raw)) != "[]" {
		t.Errorf("a memo made a gallery post: %s %v", raw, err)
	}
}

func TestPostShare_Validation(t *testing.T) {
	nine := make([]shareFile, 9)
	for n := range nine {
		nine[n] = shareFile{"x.png", []byte("x")}
	}
	for _, tc := range []struct {
		name   string
		fields map[string]string
		files  []shareFile
		want   string
	}{
		{"nothing", map[string]string{"body": " "}, nil, "write something or attach a file"},
		{"long text", map[string]string{"body": strings.Repeat("a", 1001)}, nil, "text is up to 1000 characters"},
		{"long text with file", map[string]string{"body": strings.Repeat("a", 1001)}, []shareFile{{"x.png", []byte("x")}}, "text is up to 1000 characters"},
		{"nine files", nil, nine, "a post holds up to 8 files"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testSiteRoot(t)
			res := httptest.NewRecorder()
			postShare(res, shareRequest(t, tc.fields, tc.files...))
			if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), tc.want) {
				t.Errorf("POST /share: %d %s, want 400 %q", res.Code, res.Body.String(), tc.want)
			}
		})
	}
}

func TestPostShare_RejectedFileLeavesNothing(t *testing.T) {
	needMediaTools(t)
	testSiteRoot(t)
	before := testTree(t, ".")
	res := httptest.NewRecorder()
	postShare(res, shareRequest(t, map[string]string{"body": "x"}, testPNG(t), shareFile{"fake.mp4", []byte("not a video")}))
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "file 2: unsupported file") {
		t.Fatalf("POST /share: %d %s", res.Code, res.Body.String())
	}
	testStagingEmpty(t)
	if after := testTree(t, "."); !reflect.DeepEqual(withoutTmp(after), withoutTmp(before)) {
		t.Errorf("rejected post changed files: %v", after)
	}
}

func TestPostShare_BuildFailureLeavesNoDir(t *testing.T) {
	needMediaTools(t)
	testSiteRoot(t)
	testWrite(t, "blog/all.json", `[{"id":1,"dir":"../escape","date":"2026-01-01T00:00:00Z"}]`)
	before := testTree(t, ".")
	res := httptest.NewRecorder()
	postShare(res, shareRequest(t, map[string]string{"body": "lost"}, testPNG(t)))
	if res.Code != http.StatusInternalServerError {
		t.Fatalf("POST /share: %d %s", res.Code, res.Body.String())
	}
	testStagingEmpty(t)
	if after := testTree(t, "."); !reflect.DeepEqual(withoutTmp(after), withoutTmp(before)) {
		t.Errorf("failed post changed files: %v", after)
	}
}

func withoutTmp(files map[string]string) map[string]string {
	out := map[string]string{}
	for path, content := range files {
		if path != ".tmp" && !strings.HasPrefix(path, ".tmp/") && path != ".site.lock" {
			out[path] = content
		}
	}
	return out
}

func TestShareRoute_BodyCap(t *testing.T) {
	testSiteRoot(t)
	handler := site.Auth("example.com", "test-token", 1<<10, time.Minute)(postShare)
	req := shareRequest(t, map[string]string{"body": "x"}, shareFile{"x.png", bytes.Repeat([]byte("x"), 4<<10)})
	req.Host = "example.com"
	req.Header.Set("X-Poster-Token", "test-token")
	res := httptest.NewRecorder()
	handler(res, req)
	if res.Code != http.StatusRequestEntityTooLarge || !strings.Contains(res.Body.String(), "upload is over 2 GiB") {
		t.Errorf("oversized upload: %d %s", res.Code, res.Body.String())
	}
}

func TestPostMemo_PrependsSanitized(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("blog", 0o755); err != nil {
		t.Fatal(err)
	}
	testWrite(t, "blog/all.json", "[]\n")
	testPostDirs(t)
	testWrite(t, "memos/index.json", `[{"id":4,"date":"2026-01-01T00:00:00Z","body":"older","html":"<p>older</p>\n"}]`)
	for _, body := range []string{"first\r\nline", "**loud** <script>alert(1)</script><img src=x onerror=alert(2)> [x](https://example.com/)"} {
		res := httptest.NewRecorder()
		postShare(res, blogRequest(t, map[string]string{"body": body}))
		if res.Code != http.StatusOK {
			t.Fatalf("POST /memo: %d %s", res.Code, res.Body.String())
		}
	}
	memos := testReadJSON[[]site.Memo](t, "memos/index.json")
	if len(memos) != 3 || memos[0].ID != 6 || memos[1].ID != 5 || memos[2].ID != 4 {
		t.Fatalf("memos = %+v", memos)
	}
	if memos[1].Body != "first\nline" || memos[1].HTML != "<p>first\nline</p>\n" {
		t.Errorf("memo 5 = %+v", memos[1])
	}
	if html := memos[0].HTML; strings.Contains(html, "script") || strings.Contains(html, "onerror") || strings.Contains(html, "alert") ||
		!strings.Contains(html, "<strong>loud</strong>") || !strings.Contains(html, `<a href="https://example.com/" rel="noreferrer noopener" target="_blank">x</a>`) {
		t.Errorf("memo html not sanitized: %q", html)
	}
	for _, m := range memos[:2] {
		if date, err := time.Parse(time.RFC3339, m.Date); err != nil || date.Location() != time.UTC || time.Since(date) > time.Minute {
			t.Errorf("memo %d date %q: %v", m.ID, m.Date, err)
		}
	}
}

func TestPostMemo_BuildFailureRestoresIndex(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("blog", 0o755); err != nil {
		t.Fatal(err)
	}
	testWrite(t, "blog/all.json", `[{"id":1,"dir":"../escape","date":"2026-01-01T00:00:00Z"}]`)
	testPostDirs(t)
	before := testTree(t, ".")
	res := httptest.NewRecorder()
	postShare(res, blogRequest(t, map[string]string{"body": "lost"}))
	if res.Code != http.StatusInternalServerError {
		t.Errorf("POST /memo: %d %s", res.Code, res.Body.String())
	}
	if after := testTree(t, "."); !reflect.DeepEqual(withoutTmp(after), withoutTmp(before)) {
		t.Errorf("failed memo changed files: %v", after)
	}
}

func TestPostMemo_Commit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("git unavailable: %v", err)
	}
	t.Chdir(t.TempDir())
	testGit(t, "init", "--quiet")
	for _, identity := range []string{"GIT_AUTHOR_IDENT", "GIT_COMMITTER_IDENT"} {
		if out, err := exec.CommandContext(t.Context(), "git", "var", identity).CombinedOutput(); err != nil {
			t.Skipf("inherited git identity unavailable: %v: %s", err, out)
		}
	}
	if err := os.Mkdir("blog", 0o755); err != nil {
		t.Fatal(err)
	}
	testWrite(t, "blog/all.json", "[]\n")
	testPostDirs(t)
	if _, err := site.BuildSite(); err != nil {
		t.Fatal(err)
	}
	testGit(t, "add", "--", ".")
	testGit(t, "commit", "-m", "seed")
	res := httptest.NewRecorder()
	postShare(res, blogRequest(t, map[string]string{"body": "hello", "commit": "on"}))
	if res.Code != http.StatusOK || !strings.HasSuffix(res.Body.String(), "\"memo: 001 written :: committed\"}\n") {
		t.Fatalf("POST /memo: %d %s", res.Code, res.Body.String())
	}
	if got := testGit(t, "log", "-1", "--format=%s"); got != "memo: 001\n" {
		t.Errorf("subject = %q", got)
	}
	if got := testGit(t, "diff-tree", "--no-commit-id", "--name-only", "-r", "HEAD"); got != "memos/index.json\n" {
		t.Errorf("committed = %q", got)
	}
}
