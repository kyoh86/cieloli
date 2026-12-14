package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCaptionRepair(t *testing.T) {
	a, b, both := []string{"A"}, []string{"B"}, []string{"A", "B"}
	names := map[string]identity{"A": {Name: "花子"}, "A2": {Name: "花子"}, "B": {Name: "太郎"}}
	check := func(t *testing.T, words []word, want ...string) {
		t.Helper()
		var got []string
		for _, c := range editSpeechCues(transcript{Source: source{Language: "ja"}, Words: words}, names) {
			got = append(got, c.Text)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	makeWords := func(mid []string, text string) []word {
		return []word{{span{100, 300, a}, "今"}, {span{310, 490, mid}, text}, {span{690, 1200, []string{"A2"}}, "ら行けます"}}
	}
	check(t, makeWords(both, "だった"), "今だったら行けます")
	check(t, makeWords(nil, "だった"), "今だったら行けます")
	check(t, makeWords(b, "はい"), "今", "はい", "ら行けます")
	check(t, makeWords(both, "はい"), "今", "はい", "ら行けます")
	check(t, makeWords([]string{"B", "C"}, "だった"), "今", "だった", "ら行けます")
	check(t, []word{{span{0, 210, a}, "よ"}, {span{2460, 2830, a}, "いしょ"}}, "よいしょ")
	check(t, []word{{span{0, 210, a}, "はい"}, {span{1700, 2000, a}, "では"}}, "はい", "では")
	check(t, []word{{span{0, 210, a}, "です。"}, {span{1700, 2000, a}, "次"}}, "です。", "次")
	check(t, []word{{span{0, 210, a}, "今"}, {span{3600, 4100, a}, "次"}}, "今", "次")
}

func TestPerSpeakerCaptionTiming(t *testing.T) {
	rate := editRate{Base: 100}
	lines := []editCaption{
		{start: 60, end: 100, cutStart: 0, cutEnd: 600, parts: []captionPart{{dialogue: "一", names: []string{"花子"}}}},
		{start: 130, end: 150, cutStart: 0, cutEnd: 600, parts: []captionPart{{dialogue: "二", names: []string{"太郎"}}}},
		{start: 300, end: 350, cutStart: 0, cutEnd: 600, parts: []captionPart{{dialogue: strings.Repeat("三", 38), names: []string{"花子"}}}},
		{start: 570, end: 590, cutStart: 0, cutEnd: 600, parts: []captionPart{{dialogue: "四"}}},
		{start: 600, end: 620, cutStart: 600, cutEnd: 700, parts: []captionPart{{dialogue: "五", names: []string{"花子"}}}},
	}
	all := string(renderSRT(lines, rate, true))
	if !strings.Contains(all, "00:00:00,500 --> 00:00:01,210") || !strings.Contains(all, "00:00:01,210 --> 00:00:01,750") {
		t.Fatalf("short pause: %s", all)
	}
	tracks := speakerTracks(lines, 1, rate)
	a, other := string(tracks["01-花子.srt"]), string(tracks["その他.srt"])
	if len(tracks) != 2 || !strings.Contains(a, "00:00:00,500 --> 00:00:01,250") ||
		!strings.Contains(a, "2\n00:00:02,900 --> 00:00:03,750\n三") ||
		!strings.Contains(a, "3\n00:00:06,000 --> 00:00:06,450\n五") ||
		!strings.Contains(other, "1\n00:00:01,200 --> 00:00:01,750\n太郎　二") ||
		!strings.Contains(other, "2\n00:00:05,600 --> 00:00:06,000\n四") {
		t.Fatalf("track timing: %s / %s", a, other)
	}
	if len(speakerTracks(lines, 0, rate)) != 0 {
		t.Fatal("unexpected separate tracks when disabled")
	}
}

func TestRerankAndRefreshSpeakerFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "edit")
	publish := func(file string) error {
		return saveEdit(dir, []byte("timeline"), []byte(file), map[string][]byte{file: []byte("srt")})
	}
	first, second := speakerTrackFilename(1, "A/B"), speakerTrackFilename(1, "B")
	if first != "01-A_B.srt" {
		t.Fatal(first)
	}
	if err := publish(first); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(dir, speakerTracksDir)
	if err := os.WriteFile(filepath.Join(folder, "notes.txt"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := publish(second); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(folder, first)); !os.IsNotExist(err) {
		t.Fatalf("stale file: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(folder, "notes.txt")); err != nil || string(data) != "keep" {
		t.Fatal("unrelated file lost", err)
	}
	// A file cannot replace a directory. Both caption variants must roll back.
	if err := os.Mkdir(filepath.Join(folder, first), 0700); err != nil {
		t.Fatal(err)
	}
	if err := publish(first); err == nil {
		t.Fatal("expected publish failure")
	}
	if data, err := os.ReadFile(filepath.Join(dir, "captions.srt")); err != nil || string(data) != second {
		t.Fatal("merged SRT changed after failure", err)
	}
	if data, err := os.ReadFile(filepath.Join(folder, second)); err != nil || string(data) != "srt" {
		t.Fatal("previous track lost", err)
	}
}

func TestSpeakerNameIsMetadata(t *testing.T) {
	const person = "A・B　C/D"
	const literal = "A・B　C/D　です"
	const other = "その他"
	names := map[string]identity{"S1": {Name: person}, "S2": {Name: other}, "S3": {Name: person}}
	a, b := []string{"S1"}, []string{"S2"}
	rec := transcript{Source: source{Language: "ja"}, Words: []word{
		{span{1000, 1300, a}, literal},
		{span{4000, 4700, []string{"S3"}}, "二回目"},
		{span{5100, 5500, b}, "はい"},
		{span{6000, 6400, []string{"S1", "S2"}}, "同時"},
		{span{7100, 7500, nil}, literal},
	}}
	rate := editRate{Base: 100}
	lines := editCaptions(rec, []chapterCut{{In: 0, Out: 1000, Start: 0, End: 1000, ToMS: 10000}}, rate, names)
	tracks := speakerTracks(lines, 1, rate)
	solo := string(tracks["01-A・B　C_D.srt"])
	remainder := string(tracks["その他.srt"])
	if !strings.Contains(solo, "\n"+literal+"\n") || !strings.Contains(solo, "\n二回目\n") || strings.Contains(solo, person+"　"+literal) {
		t.Fatalf("dedicated track lost literal speech or inserted a label: %q", solo)
	}
	for _, want := range []string{other + "　はい", person + "・" + other + "　同時", literal} {
		if !strings.Contains(remainder, "\n"+want+"\n") {
			t.Errorf("missing %q in %q", want, remainder)
		}
	}
	if !strings.Contains(string(renderSRT(lines, rate, true)), "\n"+person+"　"+literal+"\n") {
		t.Fatal("combined track missing structured label or literal speech")
	}
	// Several source lines may land on the same video frame.
	mixed := editCaption{parts: []captionPart{{"私", []string{"A"}}, {"君", []string{"B"}}}, end: 1, cutEnd: 100}
	if got := string(speakerTracks([]editCaption{mixed}, 10, rate)["その他.srt"]); !strings.Contains(got, "A　私\nB　君\n") {
		t.Fatal("ambiguous frame lost individual labels", got)
	}
}
