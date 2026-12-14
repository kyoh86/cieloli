package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestChapterBoundaries(t *testing.T) {
	items := []topic{{}, {}, {}}
	for _, invalid := range [][]chapterStart{nil, {{2, "冒頭"}}, {{1, "冒頭"}, {1, "重複"}}, {{1, "冒頭"}, {4, "範囲外"}}, {{1, "冒頭"}, {3, "後半"}, {2, "逆順"}}, {{1, " "}}} {
		if _, err := makeChapters(items, invalid); err == nil {
			t.Fatalf("accepted invalid starts: %+v", invalid)
		}
	}
	chapters, err := makeChapters(nil, nil)
	if err != nil || len(chapters) != 0 {
		t.Fatal(chapters, err)
	}
}

func TestChapterAudioUsesOriginalTimestamps(t *testing.T) {
	src := source{Path: `/mnt/d/配信/テスト "#190".mp4`, Start: 90000}
	items := []topic{{ID: "T001", Evidence: []topicQuote{
		{timeRange{90123, 92000}, "S01", "こんにちは"},
		{timeRange{93456, 95000}, "S02", "どうも"},
	}}}
	var page bytes.Buffer
	if err := writeChapterHTML(&page, src, []chapter{{ID: "C01", Topics: items}}, nil); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	for _, want := range []string{`data-start-ms="90123"`, `data-start-ms="93456"`, `data-path="/mnt/d/配信/テスト &#34;#190&#34;.mp4"`} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Count(html, `class="listen"`) != 2 || strings.Count(html, "<audio ") != 1 {
		t.Error("expected both quotes to share one player")
	}
}

func TestChapterCatalogAndOfflinePick(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "topics.json")
	out := filepath.Join(dir, "chapters.json")
	const privateText = "根拠だけに出る台詞"
	items := []topic{
		{ID: "T001", timeRange: timeRange{90000, 95000}, Title: "日曜の朝", Summary: "店を開ける"},
		{ID: "T002", timeRange: timeRange{98000, 100000}, Title: "朝の電話", Summary: "電話がかかる"},
		{ID: "T003", timeRange: timeRange{105000, 110000}, Title: "<伝言>", Summary: "伝言を頼む", Evidence: []topicQuote{{timeRange{109000, 110000}, "S01", privateText}}},
	}
	src := catalog{Format: catalogFormat, TranscriptID: "recording", TranscriptPath: "transcript.json", Source: source{Path: "source.mp4"}, Complete: true, Topics: items}
	if err := saveJSON(input, src); err != nil {
		t.Fatal(err)
	}
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Input string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !strings.Contains(req.Input, "<伝言>") || strings.Contains(req.Input, privateText) || strings.Contains(req.Input, items[0].Summary) {
			t.Errorf("unexpected chapter input: %q, %v", req.Input, err)
		}
		calls++
		answer := `{"chapters":[{"first":1,"title":"開店"},{"first":3,"title":"<伝言>"}]}`
		json.NewEncoder(w).Encode(map[string]any{"status": "completed", "usage": map[string]int{"input_tokens": 10}, "output": []any{map[string]any{"type": "message", "content": []any{map[string]string{"type": "output_text", "text": answer}}}}})
	}))
	defer server.Close()
	build := func() error {
		return chaptersCommand(context.Background(), flag.NewFlagSet("chapters", flag.ContinueOnError), []string{"-out", out, input}, server.URL)
	}
	t.Setenv("OPENAI_API_KEY", "test")
	if err := build(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_API_KEY", "")
	if err := build(); err != nil || calls != 1 {
		t.Fatal(err, calls)
	}
	var b chapterCatalog
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatal(err)
	}
	if !b.Complete || len(b.Chapters) != 2 || len(b.Usage) != 1 || b.Chapters[0].End != 100000 || b.Chapters[1].Start != 105000 || !reflect.DeepEqual(b.Chapters[0].Topics, items[:2]) || !reflect.DeepEqual(b.Chapters[1].Topics, items[2:]) {
		t.Fatal(b)
	}
	var html bytes.Buffer
	if err := writeChapterHTML(&html, src.Source, b.Chapters, b.Gaps); err != nil || strings.Contains(html.String(), "<伝言>") || !strings.Contains(html.String(), "&lt;伝言&gt;") {
		t.Fatal(err)
	}
	picks := filepath.Join(dir, "selected.json")
	if err := run(context.Background(), []string{"pick", "-out", picks, out, "T003", "T001"}); err != nil {
		t.Fatal(err)
	}
	var selection topicSelection
	data, err := os.ReadFile(picks)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &selection); err != nil || !reflect.DeepEqual(selection.Topics, []topic{items[2], items[0]}) || selection.TranscriptPath != src.TranscriptPath {
		t.Fatal(err, selection)
	}
	src.Topics[0].Title = "訂正"
	if err := saveJSON(input, src); err != nil {
		t.Fatal(err)
	}
	if err := build(); err == nil || !strings.Contains(err.Error(), "different input") {
		t.Fatal("accepted stale chapters", err)
	}
}
