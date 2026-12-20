package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanTitleAndEpisode(t *testing.T) {
	title := "【#ストグラseason2】ねずみさんと新車いっぱい #99"
	if got := cleanTitle(title); got != "ねずみさんと新車いっぱい" {
		t.Fatalf("cleanTitle = %q", got)
	}
	if got := episode(title); got != 99 {
		t.Fatalf("episode = %g", got)
	}
	if got := episode("94.ねずみさんとてにみゅ"); got != 94 {
		t.Fatalf("episode dotted = %g", got)
	}
	if got := episode("【#ストグラ】94.ねずみさんとてにみゅ"); got != 94 {
		t.Fatalf("episode tagged dotted = %g", got)
	}
	if got := cleanTitle("【#ストグラseason2】ねずみさんとダンスれんしゅう #125-②"); got != "ねずみさんとダンスれんしゅう②" {
		t.Fatalf("cleanTitle split = %q", got)
	}
	if got := keyFor("ねずみさんとダンスれんしゅう②", 125); got != "ep:125:part:02" {
		t.Fatalf("keyFor split = %q", got)
	}
}

func TestYouTubeKeepsTwitchDate(t *testing.T) {
	entries := map[string]Entry{}
	upsertTwitch(entries, Video{
		ID:    "2793230993",
		Title: "【#ストグラseason2】ねずみさんと新車いっぱい #99",
		// zero time is fine for this merge test; set date directly below.
	})
	for k, e := range entries {
		e.Date = "2026/06/10"
		entries[k] = e
	}
	upsertYouTube(entries, Video{
		ID:    "youtube-id",
		Title: "【#ストグラseason2】ねずみさんと新車いっぱい #99",
	})
	e := entries["ep:099"]
	if e.Date != "2026/06/10" {
		t.Fatalf("date = %q", e.Date)
	}
	if e.Source != "youtube" || e.YouTubeID != "youtube-id" || e.TwitchID != "2793230993" {
		t.Fatalf("entry = %#v", e)
	}
}

func TestSplitEpisodeKeepsMultipleParts(t *testing.T) {
	entries := map[string]Entry{}
	upsertTwitch(entries, Video{
		ID:    "twitch-1",
		Title: "【#ストグラseason2】ねずみさんとダンスれんしゅう #125-①",
	})
	upsertTwitch(entries, Video{
		ID:    "twitch-2",
		Title: "【#ストグラseason2】ねずみさんとダンスれんしゅう #125-②",
	})
	if len(entries) != 2 {
		t.Fatalf("len = %d entries = %#v", len(entries), entries)
	}
	upsertYouTube(entries, Video{
		ID:    "youtube-2",
		Title: "【#ストグラseason2】ねずみさんとダンスれんしゅう #125-②",
	})
	first := entries["ep:125:part:01"]
	second := entries["ep:125:part:02"]
	if first.TwitchID != "twitch-1" || first.YouTubeID != "" {
		t.Fatalf("first = %#v", first)
	}
	if second.TwitchID != "twitch-2" || second.YouTubeID != "youtube-2" {
		t.Fatalf("second = %#v", second)
	}
}

func TestUnmarkedFirstPartSurvivesResync(t *testing.T) {
	first := Video{ID: "first", Title: "ねずみさんとけいトラック #11"}
	second := Video{ID: "second", Title: "ねずみさんとけいトラック #11-②"}
	for _, order := range [][]Video{{first, second}, {second, first}} {
		entries := map[string]Entry{}
		for range 2 {
			for _, v := range order {
				upsertYouTube(entries, v)
			}
			upsertTwitch(entries, Video{ID: "stream", Title: first.Title})
			entries = stateIndex(State{Entries: sortedEntries(entries)})
			a, b := entries["ep:011:part:01"], entries["ep:011:part:02"]
			if len(entries) != 2 || a.YouTubeID != "first" || a.TwitchID != "stream" || b.YouTubeID != "second" || b.TwitchID != "" {
				t.Fatalf("order %v: %#v", order, entries)
			}
		}
	}
}

func TestInterludeIsSeparateFromWholeEpisode(t *testing.T) {
	entries := map[string]Entry{}
	a := Video{ID: "main", Title: "ねずみさんとロスハロ #171"}
	b := Video{ID: "extra", Title: "ねずみさんととりっくおあとりーと #171.5"}
	upsertTwitch(entries, b)
	upsertTwitch(entries, a)
	upsertYouTube(entries, a)
	upsertYouTube(entries, b)
	entries = stateIndex(State{Entries: sortedEntries(entries)})
	main, extra := entries["ep:171"], entries["ep:171.5"]
	if len(entries) != 2 || main.YouTubeID != "main" || main.TwitchID != "main" ||
		extra.YouTubeID != "extra" || extra.TwitchID != "extra" || extra.Episode != 171.5 || extra.Title != "ねずみさんととりっくおあとりーと" {
		t.Fatalf("entries = %#v", entries)
	}
}

func TestExtractPlaylistVideo(t *testing.T) {
	videos := extractYouTubeVideos(map[string]any{
		"playlistVideoRenderer": map[string]any{
			"videoId": "KjVog-RrBL4",
			"title":   map[string]any{"runs": []any{map[string]any{"text": "【#ストグラseason2】ねずみさんと…？ #01-②"}}},
		},
	})
	entries := map[string]Entry{}
	for _, v := range videos {
		upsertYouTube(entries, v)
	}
	if len(entries) != 1 || entries["ep:001:part:02"].YouTubeID != "KjVog-RrBL4" {
		t.Fatalf("entries = %#v", entries)
	}
}

func TestSeasonlessYouTubeDoesNotPassSeasonFilter(t *testing.T) {
	titles := []string{
		"94.ねずみさんとてにみゅ",
		"129.ねずみさんとカジノのけいひん",
		"130.ねずみさんとホットドッグやさん",
	}
	for _, title := range titles {
		if wanted(title, "ねずみさん", "season2") {
			t.Fatalf("wanted accepted seasonless title %q", title)
		}
	}
}

func TestExtractYouTubeVideosFromVideoRenderer(t *testing.T) {
	videos := extractYouTubeVideos(map[string]any{
		"videoRenderer": map[string]any{
			"videoId": "4qICkUzAPcA",
			"title": map[string]any{
				"runs": []any{
					map[string]any{"text": "【#ストグラseason2】ねずみさんとけっこんテロ！？ #101"},
				},
			},
		},
	})
	if len(videos) != 1 {
		t.Fatalf("len = %d", len(videos))
	}
	if videos[0].ID != "4qICkUzAPcA" || episode(videos[0].Title) != 101 {
		t.Fatalf("video = %#v", videos[0])
	}
}

func TestRenderAtWiki(t *testing.T) {
	out := renderAtWiki([]Entry{{
		Key:       "ep:001",
		Episode:   1,
		Date:      "2026/06/10",
		Title:     "ねずみさんと新車いっぱい",
		YouTubeID: "youtube-id",
	}}, "未確認")
	if !strings.Contains(out, "#region(6月,open)&bold(){6月}") {
		t.Fatalf("missing month region:\n%s", out)
	}
	if !strings.Contains(out, "https://www.youtube.com/watch?v=youtube-id") {
		t.Fatalf("missing youtube link:\n%s", out)
	}
}

func TestParseAtWikiSeed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "seed.atwiki")
	err := os.WriteFile(path, []byte("|2026/06/10|&color(#ff0000){&icon_fa(fa-brands fa-youtube fa-fw)}&nbsp;[[ねずみさんと新車いっぱい>>https://www.youtube.com/watch?v=youtube-id]]|\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := parseAtWikiSeed(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("len = %d", len(entries))
	}
	if entries[0].Date != "2026/06/10" || entries[0].YouTubeID != "youtube-id" {
		t.Fatalf("entry = %#v", entries[0])
	}
}

func TestSplitAtWikiSeedUsesVideoIDs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seed.atwiki")
	row := "|2026/01/09|&icon_fa(foo)&nbsp;ねずみさんとけいトラック [[01>>https://www.youtube.com/watch?v=B-CN4_SxWys]] , [[02>>https://www.youtube.com/watch?v=BKK9YJ2WjHs]]|\n"
	if err := os.WriteFile(path, []byte(row), 0o600); err != nil {
		t.Fatal(err)
	}
	seeds, err := parseAtWikiSeed(path)
	if err != nil || len(seeds) != 2 {
		t.Fatal(seeds, err)
	}
	for _, seedFirst := range []bool{true, false} {
		entries := map[string]Entry{}
		if seedFirst {
			for _, seed := range seeds {
				mergeSeed(entries, seed)
			}
		}
		upsertYouTube(entries, Video{ID: "B-CN4_SxWys", Title: "ねずみさんとけいトラック #11"})
		upsertYouTube(entries, Video{ID: "BKK9YJ2WjHs", Title: "ねずみさんとけいトラック #11-②"})
		for _, seed := range seeds {
			mergeSeed(entries, seed)
		}
		a, b := entries["ep:011:part:01"], entries["ep:011:part:02"]
		if len(entries) != 2 || a.Date != "2026/01/09" || b.Date != a.Date ||
			a.YouTubeID != "B-CN4_SxWys" || b.YouTubeID != "BKK9YJ2WjHs" {
			t.Fatalf("seed first %v: %#v", seedFirst, entries)
		}
	}
}
