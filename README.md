my live neocities page & posting automation

## posting

`go run ./poster` opens a local form for weblog posts, gallery frames and memos. It prepends the item to its canonical data file, converts images to webp (`magick` on PATH) and rebuilds. The live preview is rendered by the same goldmark + bluemonday pipeline the build uses (`POST /preview`), so what it shows is what ships.

Four files are canonical: `blog/all.json`, `stories/all.json`, `gallery/index.json` and `memos/index.json`. Edit those, never the derived files. The build regenerates everything else from them: `blog/index.json` and `stories/index.json` (summaries; a weblog excerpt is the first 220 bytes of the rendered, tag-stripped body), every `post.json` (a per-post export, overwritten on each build), the static blog and story pages, `blog/index.html`, `stories/index.html`, `sitemap.xml`, `feed.xml` (weblog posts and stories, newest 20), `stories.xml` (every story) and `llms.txt`. A post's `quote` shows under its title. `go run ./poster -build` rebuilds without posting; run it after hand-editing a canonical file or the templates in `internal/site/`.

Memos are short asides (up to 1000 characters of markdown, plus up to 8 gallery images) kept newest first in `memos/index.json`; the homepage places each one between the weblog posts around its timestamp. The build fills each memo's `html` from its `body`, so edit `body` and rebuild. That `html` is the same goldmark + bluemonday output the weblog pages carry, which is why `site.js` inserts it with `innerHTML`; nothing else on the homepage does. A memo sits directly before the first post older than it, so it never moves a post to another page: newer than every post puts it on top of page 1, older than every post puts it at the end of the last page. `#memo-N` opens the page holding memo N and scrolls to it; `#stories` opens the stories tab.

YouTube links in a memo (watch, `youtu.be`, shorts, live and embed URLs, with an optional `t=` start) also land in its derived `videos` list, one entry per video id. `site.js` shows each as a thumbnail under the memo and swaps in a `youtube-nocookie.com` player on click, so YouTube gets no request until a reader plays it. The poster's preview shows the thumbnails too; its CSP allows `i.ytimg.com` images and nothing else external.

The gallery is the only image store. The poster's `gallery / memo` tab takes text (markdown, up to 1000 characters), up to 8 images, gallery tags and a `post as memo` checkbox (on by default):

- every image becomes a gallery frame, `gallery/NNN-slug/image.webp` (at most 2000 px) plus `thumb.webp` (800 px). Its caption is the text as plain words, its slug the first 8 of them
- with `post as memo` on, the text becomes memo N and each frame stores `memo: N`. The build derives the memo's `images` list from those frames, oldest first, so a memo's pictures are edited in `gallery/index.json`. A frame naming a memo that doesn't exist fails the build
- with it off, the post is gallery-only and needs at least one image

It commits as `memo: NNN`, or `post: gallery/<dir>` for a gallery-only post. On the homepage a memo's images show as a grid, and clicking one opens the same viewer the gallery uses; a gallery frame that belongs to a memo links back to `#memo-N` from the viewer.

The previews render inside an iframe that loads the live `site.css`, using the site's own markup: a weblog post as its post-page card, a memo as its strip (with its rainbow hue and next id), and the new frames as gallery tiles.

Markdown is goldmark with tables (and column alignment), strikethrough, autolinks, task lists, definition lists, footnotes and heading ids, plus raw `<kbd>`, `<mark>` and `<details>`/`<summary>`. Fenced code keeps its `language-x` class. Footnote ids in a memo carry an `mN-` prefix, because several memos share the homepage. bluemonday's UGC policy sanitizes the result, with checkbox inputs, cell `align` and code language classes allowed on top.

`index.html` on `file://` shows "signal lost" (fetch is blocked); use the poster's `view site` link. Tick `git commit` / `git push` in the form; pushing `main` deploys everything except `poster/`, `internal/`, `writer/`, `cf-worker/` and `webring/`.

The deploy workflow uploads `index.html`, `shrine.html`, `robots.txt`, `sitemap.xml`, `feed.xml`, `llms.txt`, `stories.xml` and `assets/`, `blog/`, `gallery/`, `stories/`, `memos/`, `themes/`, and prunes remote files only inside those six directories.

`internal/site` holds what both binaries share: the build and its templates, atomic json writes, image conversion, the git commit/push step, the preview handler and the loopback guard: `Auth` (token, `Host`, body cap, deadline) on every API route, plus `Locked` (in-process mutex and the cross-process `.site.lock`) on the routes that write. A write that fails, or whose build fails, is undone and the site rebuilt, so the derived files match the canonical ones again.

## stories

`go run ./writer` opens a local app for short fiction, with the poster's security model: it listens on `127.0.0.1` with a per-run token, and every write checks the token and the `Host` header. The sidebar lists drafts (title, last save, word count, `edits ::STORY.NNN` when it's editing a published story) and published stories from `stories/index.json`. The editor has title, tags, summary, author, a cover image, a markdown body and a live preview with word count and read time (words / 230 rounded down, at least 1 min). The preview and the word count come from the build's own renderer, so they match the published page.

Drafts live in `writer/drafts/<id>.json` (plus `<id>.webp` for a cover). That directory is gitignored because the repo is public: an unpublished story never gets committed. Draft ids are 16 hex chars and every route checks them before touching disk.

Autosave fires 1 s after the last keystroke, every 30 s while there are unsaved changes, and when the tab is hidden or closed (keepalive fetch). The status bar shows `saved HH:MM:SS`, `saving...`, `unsaved changes` or the error. Each save carries the draft's rev; a stale rev (the same draft open in two tabs) gets a 409, autosave pauses and you pick `reload saved copy` or `keep mine`.

| action | does |
|---|---|
| publish | needs title and body. A new story gets the next id, `stories/NNN-slug/`, a date and an entry in `stories/all.json` (+ `image.webp`); the build writes its `post.json` and index entry; the draft is deleted. Commits as `story: stories/<dir>` |
| publish update | a draft opened from a published story keeps its id, dir and date, sets `updated` and replaces the cover or drops it |
| edit | on a published story: reopens the draft already linked to it, or copies its `stories/all.json` entry and the cover into a new one |
| unpublish | moves the story back into a draft, removes its dir and its `stories/all.json` entry, rebuilds. Second click to confirm |
| delete | removes a draft and its cover. Second click to confirm |

A failed publish restores `stories/all.json` and the story dir, then rebuilds the derived files. Scene breaks are markdown `---`, rendered as `◈ ◈ ◈`.

The build turns `stories/all.json` into `stories/<dir>/index.html` (reading layout, newer/older links, `ShortStory` JSON-LD), the list at `stories/index.html`, `stories.xml` (every story, full text) and `/stories/` entries in `sitemap.xml` and `llms.txt`. `feed.xml` mixes weblog posts and stories by date, newest 20, story items tagged `story`. The homepage `stories` tab reads `stories/index.json`.

## themes

`themes/<name>/` holds alternate front ends that read the same data as the homepage (`blog/index.json`, `blog/all.json`, `memos/index.json`, `gallery/index.json`, `stories/*.json`, the webring from GitHub) through `../../`, so they need no build step. Aether also reads the uplinks, bio, info rows and side note out of the homepage's own `index.html`, so a profile change is one edit there.

`themes/aether/` draws the whole site in WebGL: a fragment shader renders the sky, utility poles and wires with signal pulses, the UI is rasterized into a texture, and a post pass adds blur behind panels, barrel warp, chromatic fringe, scanlines and grain. Hash routes (`#/weblog`, `#/memos`, `#/post/122`, `#/story/3`, `#/frame/7`) keep the back button working. Keys: `1`-`7` sections, `j`/`k` or arrows scroll, space pages, esc goes back. The background drops to a lower resolution after two 2 s windows under 40 fps. Without WebGL it shows a link to the plain site.

## old assets

`old-assets/` holds retired images that stay in the repo but never deploy: the workflow only uploads the paths it lists, so nothing there reaches Neocities. Move a file there from `assets/` and the next deploy prunes it from the site.

## effects budget

`assets/js/effects.js` measures fps over 2 s windows. Two windows under 40 fps drop one effect tier (`data-fx` on `<html>`); the tier is kept in `sessionStorage` for the rest of the visit. If even tier 3 stays under 40, the effects aren't the bottleneck (a 30 Hz power-saving cap, say): it goes back to the richest tier within 2 fps of the best and stops probing. The homepage side note shows `fps / fx tier`.

| tier | drops |
|---|---|
| 1 | cursor trails, cloud glow, cloud rate halved, animated static gif (swapped for a jittered still tile), ring and subtitle color cycling |
| 2 | static and wallpaper glitch animation, cloud motion, flag color cycling, card backdrop blur (cards go more opaque), shrine canvas at 1x |
| 3 | static overlay, every CSS animation (paused in place), shrine trail and mote counts |

To preview a tier: `sessionStorage.setItem('fx-tier', '2'); sessionStorage.setItem('fx-lock', '1')` in the console, then reload. `sessionStorage.clear()` re-enables probing.

## api worker

`cf-worker/` runs on `api.requiem.moe`. CORS is `https://requiem.moe` only. Don't set `Access-Control-Allow-Origin` in zone header rules, they overwrite the Worker.

**views.** A cron samples the Neocities info API every 10 minutes into D1; `GET /views` returns the latest Monday snapshot plus the change since the Monday before, cached per location until next Monday.

**anonymous q&a.** The homepage `::ASK` card shows the latest answer; its overlay takes questions and lists every answer, 20 per page.

| route | auth | does |
|---|---|---|
| `GET /qa?before=<cursor>` | public | answered questions, newest first: `{ total, items, next }`, `next` is the cursor for the next page or `null` |
| `POST /qa` | public | `{ "question": "..." }`, 1-500 characters, 3 per minute per IP. A filled `website` honeypot gets a silent 204 and nothing is stored |
| `GET /qa/inbox` | bearer | up to 200 questions: unanswered first, then newest |
| `PUT /qa/<id>` | bearer | `{ "answer": "..." }`, 1-4000 characters; editing an answer keeps its original answered time |
| `DELETE /qa/<id>` | bearer | removes the question |

Only the question text and timestamps are stored; the IP is used for rate limiting and never written to D1. Answer from the poster's `q&a` tab: copy `poster/.env.example` to `poster/.env` (gitignored), set `QA_TOKEN`, then `go run ./poster`. Real environment variables override the file; `QA_API=http://127.0.0.1:8787` points it at `npm run dev`. The token is set once with `npx wrangler secret put QA_TOKEN`; for Miniflare put `QA_TOKEN=...` in `cf-worker/.dev.vars` (gitignored).

Deploy from `cf-worker/`: `npm install`, `npx wrangler login`, `npm run deploy` (applies new D1 migrations first). `npm run dev` for Miniflare after `npx wrangler d1 migrations apply requiem-api --local`; fire the cron with `curl "http://127.0.0.1:8787/__scheduled?cron=*/10+*+*+*+*"`. An empty `package.json` at the repo root breaks esbuild.

Zone security rules for `api.requiem.moe` (dashboard, free plan): block methods other than `GET`/`POST`/`PUT`/`DELETE`/`OPTIONS`, block paths other than `/views`, `/qa` and `/qa/*`, block requests without `origin: https://requiem.moe` except paths starting with `/qa/` (the poster sends no origin; disable while debugging), rate limit 20 req / 10 s per IP. Don't use Under Attack mode; its JS challenge breaks `fetch`.

## webring

`webring/webring.json` is the member list. To add yours, open a PR appending:

```json
{ "url": "https://your.site/", "banner": "https://your.site/banner.png" }
```

`banner` is an 88x31 image, an absolute URL or a file you add under `webring/`. Merged changes show up on the homepage without a deploy.
