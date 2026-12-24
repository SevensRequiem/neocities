package site

import (
	"reflect"
	"strings"
	"testing"
)

func ytVideo(id string, extra string, start string) string {
	href := "https://www.youtube.com/watch?v=" + id
	if start != "" {
		href += "&amp;t=" + start + "s"
	}
	return `<div class="yt" data-yt-id="` + id + `"` + extra + `><a class="yt-play" href="` + href + `" rel="noreferrer noopener" target="_blank"><img class="yt-thumb" src="https://i.ytimg.com/vi/` + id + `/hqdefault.jpg" alt="youtube video" loading="lazy"/></a></div>`
}

func ytList(list string) string {
	return `<div class="yt yt-list" data-yt-list="` + list + `"><a class="yt-play" href="https://www.youtube.com/playlist?list=` + list + `" aria-label="youtube playlist" rel="noreferrer noopener" target="_blank"></a></div>`
}

func TestRender_EmbedsYouTubeInPlace(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		videos           []Video
	}{
		{"bare url alone", "https://www.youtube.com/watch?v=dQw4w9WgXcQ", ytVideo("dQw4w9WgXcQ", "", ""), []Video{{ID: "dQw4w9WgXcQ"}}},
		{
			"bare url ends a line of text", "As of posting, the latest dev video: https://youtu.be/dQw4w9WgXcQ?t=3700",
			"<p>As of posting, the latest dev video:</p>" + ytVideo("dQw4w9WgXcQ", ` data-yt-start="3700" data-yt-time="1:01:40"`, "3700"), []Video{{ID: "dQw4w9WgXcQ", Start: 3700}},
		},
		{
			"playlist then text and url", "https://www.youtube.com/playlist?list=PLabcdefghijk\n\nPost mood: https://www.youtube.com/watch?v=aaaaaaaaaaa&t=90",
			ytList("PLabcdefghijk") + "\n<p>Post mood:</p>" + ytVideo("aaaaaaaaaaa", ` data-yt-start="90" data-yt-time="1:30"`, "90"), []Video{{List: "PLabcdefghijk"}, {ID: "aaaaaaaaaaa", Start: 90}},
		},
		{
			"url on its own line after text", "song now?\nhttps://youtu.be/bbbbbbbbbbb\nafter",
			"<p>song now?</p>" + ytVideo("bbbbbbbbbbb", "", "") + "<p>after</p>", []Video{{ID: "bbbbbbbbbbb"}},
		},
		{
			"named link stays and embed follows", `hello <a href="https://www.youtube.com/watch?v=S8EeDBqyPtk">song</a> bye`,
			`<p>hello <a href="https://www.youtube.com/watch?v=S8EeDBqyPtk" rel="noreferrer noopener" target="_blank">song</a> bye</p>` + ytVideo("S8EeDBqyPtk", "", ""), []Video{{ID: "S8EeDBqyPtk"}},
		},
		{
			"duplicate embeds once", "https://youtu.be/cccccccccc1\n\nagain https://www.youtube.com/watch?v=cccccccccc1",
			ytVideo("cccccccccc1", "", "") + "\n<p>again <a href=\"https://www.youtube.com/watch?v=cccccccccc1\" rel=\"noreferrer noopener\" target=\"_blank\">https://www.youtube.com/watch?v=cccccccccc1</a></p>\n", []Video{{ID: "cccccccccc1"}},
		},
		{
			"link in a list stays and embed follows the list", "- item https://youtu.be/dddddddddd1\n- two",
			"<ul>\n<li>item <a href=\"https://youtu.be/dddddddddd1\" rel=\"noreferrer noopener\" target=\"_blank\">https://youtu.be/dddddddddd1</a></li>\n<li>two</li>\n</ul>" + ytVideo("dddddddddd1", "", ""), []Video{{ID: "dddddddddd1"}},
		},
		{
			"bare url mid-sentence is not split", "check https://youtu.be/eeeeeeeeee1 out, it's good",
			"<p>check <a href=\"https://youtu.be/eeeeeeeeee1\" rel=\"noreferrer noopener\" target=\"_blank\">https://youtu.be/eeeeeeeeee1</a> out, it&#39;s good</p>" + ytVideo("eeeeeeeeee1", "", ""), []Video{{ID: "eeeeeeeeee1"}},
		},
		{"no videos", "plain https://example.com/", "<p>plain <a href=\"https://example.com/\" rel=\"noreferrer noopener\" target=\"_blank\">https://example.com/</a></p>\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, videos, err := render(tc.body)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != strings.TrimSuffix(tc.want, "\n")+"\n" || !reflect.DeepEqual(videos, tc.videos) {
				t.Errorf("render(%q)\n got %s %v\nwant %s %v", tc.body, got, videos, tc.want, tc.videos)
			}
			if again := embedSanitizer.Sanitize(string(got)); again != string(got) {
				t.Errorf("second sanitize changed the output:\n got %s\nwant %s", again, got)
			}
		})
	}
}

func TestRender_EmbedLeavesNoTextBehind(t *testing.T) {
	body := "listen https://youtu.be/dQw4w9WgXcQ?t=90\n\nhttps://youtube.com/playlist?list=PLabcdefghijk"
	if got := strings.Join(strings.Fields(Plain(body)), " "); got != "listen" {
		t.Errorf("Plain = %q, want only the surrounding text", got)
	}
	if Words(body) != 1 {
		t.Errorf("Words = %d, want 1", Words(body))
	}
}

func TestRender_StripsForgedEmbeds(t *testing.T) {
	for _, body := range []string{
		`<div class="yt" data-yt-id="bad" onclick="alert(1)"><a class="yt-play" href="javascript:alert(1)" onclick="x">x</a></div>`,
		`<div class="yt" data-yt-id="aaaaaaaaaaa" onclick="alert(1)">x</div>`,
		`<div class="yt yt-list x" data-yt-list="a b" data-yt-start="-1"><img class="yt-thumb" src="https://evil.example/x.png" onerror="alert(1)"></div>`,
	} {
		got, _, err := render(body)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"onclick", "onerror", "javascript:", "data-yt", `class="yt`} {
			if strings.Contains(string(got), bad) {
				t.Errorf("render(%q) = %s, still contains %q", body, got, bad)
			}
		}
	}
}

func TestYoutubeLink(t *testing.T) {
	for href, want := range map[string]Video{
		"https://www.youtube.com/watch?v=fsbikR9o8UI":                      {ID: "fsbikR9o8UI"},
		"https://youtube.com/watch?list=PLabcdefghijk&v=fsbikR9o8UI&t=90":  {ID: "fsbikR9o8UI", Start: 90},
		"https://youtu.be/fsbikR9o8UI?t=1m30s":                             {ID: "fsbikR9o8UI", Start: 90},
		"https://youtu.be/fsbikR9o8UI?t=-5":                                {ID: "fsbikR9o8UI"},
		"https://youtu.be/fsbikR9o8UI?t=99999999":                          {ID: "fsbikR9o8UI"},
		"https://www.youtube.com/shorts/aaaaaaaaaaa":                       {ID: "aaaaaaaaaaa"},
		"https://youtube.com/live/bbbbbbbbbbb":                             {ID: "bbbbbbbbbbb"},
		"https://www.youtube-nocookie.com/embed/ccccccccccc":               {ID: "ccccccccccc"},
		"https://www.youtube.com/playlist?list=PLabcdefghijk":              {List: "PLabcdefghijk"},
		"https://www.youtube.com/embed/videoseries?list=PLabcdefghijk":     {List: "PLabcdefghijk"},
		"https://m.youtube.com/watch?v=ddddddddddd":                        {ID: "ddddddddddd"},
		"https://music.youtube.com/watch?v=eeeeeeeeeee&list=PLabcdefghijk": {ID: "eeeeeeeeeee"},
		"https://youtu.be/short":                                           {},
		"https://youtu.be/":                                                {},
		"https://evilyoutube.com/watch?v=fsbikR9o8UI":                      {},
		"https://www.youtube.com/@SevensRequiem":                           {},
		"https://www.youtube.com/playlist?list=short":                      {},
		"ftp://youtu.be/fsbikR9o8UI":                                       {},
		"javascript:alert(1)":                                              {},
	} {
		got, ok := youtubeLink(href)
		if ok != (want != Video{}) || got != want {
			t.Errorf("youtubeLink(%q) = %+v, %v; want %+v", href, got, ok, want)
		}
	}
}
