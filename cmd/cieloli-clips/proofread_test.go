package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestProofCaptionBoundaries(t *testing.T) {
	n := map[string]identity{"A": {Name: "写洛"}, "B": {Name: "別人"}}
	tr := transcript{Source: source{Language: "ja"}, Words: []word{
		{span{100, 400, []string{"A"}}, "そう"},
		{span{1600, 2000, []string{"A"}}, "じゃなくて"},
		{span{3200, 3600, []string{"A"}}, "しゃらく"},
		{span{3800, 4000, []string{"B"}}, "はい"},
	}}
	parts := cues(tr)
	var a proofAnswer
	if err := json.Unmarshal([]byte(`{"replacements":[{"cue":3,"from":"しゃらく","to":"写洛"},{"cue":3,"from":"いない名前","to":"別人"},{"cue":2,"from":"じゃ","to":"書\n換"}],"boundaries":[{"cue":2,"action":"join"},{"cue":3,"action":"separate"},{"cue":4,"action":"join"}]}`), &a); err != nil {
		t.Fatal(err)
	}
	changes := proofChanges(a, parts, 0, len(parts), n)
	if len(changes) != 2 {
		t.Fatal(changes)
	}
	p := proofChapter{Complete: true, Changes: changes}
	got := p.captions(tr, n)
	if len(got) != 3 || got[0].Text != "そうじゃなくて" || got[0].Start != 100 || got[0].End != 2000 || got[1].Text != "写洛" || !slices.Equal(got[1].Speakers, []string{"A"}) || got[2].Text != "はい" {
		t.Fatal(got)
	}
	if parts[2].Text != "しゃらく" || tr.Words[2].Text != "しゃらく" {
		t.Fatal("changed raw transcript")
	}
	diffs := p.differences(tr, n)
	if len(diffs) != 1 || !slices.Equal(diffs[0].Before, []string{"そう", "じゃなくてしゃらく"}) || !slices.Equal(diffs[0].After, []string{"そうじゃなくて", "写洛"}) {
		t.Fatal(diffs)
	}
	noChange := proofChapter{Complete: true, Changes: []proofChange{{Cue: 2, timeRange: timeRange{1600, 2000}, Before: "じゃなくて", After: "じゃなくて", Boundary: "separate"}}}
	if diffs := noChange.differences(tr, n); len(diffs) != 0 {
		t.Fatal("unchanged boundary appeared in review", diffs)
	}
	if got := proofChanges(a, parts, 2, 3, n); len(got) != 1 || got[0].Cue != 3 {
		t.Fatal("modified neighboring context", got)
	}
	n["A"] = identity{Mixed: true}
	if proofBoundary(parts, 1, n) {
		t.Fatal("mixed voice accepted")
	}
	tr.Words[1].Start = 3100
	if proofBoundary(cues(tr), 1, map[string]identity{}) {
		t.Fatal("long gap accepted")
	}
}

func TestProofResumesAtBatchBoundary(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "local-test")
	dir := t.TempDir()
	tr := transcript{ID: "test", Complete: true, Source: source{Language: "ja"}}
	for i := range 103 {
		start := int64(i) * 1500
		tr.Words = append(tr.Words, word{span{start, start + 100, []string{"S1"}}, "シャラク"})
	}
	book := chapterCatalog{TranscriptID: tr.ID, Source: tr.Source, Complete: true, Chapters: []chapter{{ID: "C01", Title: "野宿", timeRange: timeRange{0, 155000}, Topics: []topic{{Title: "夜の山", timeRange: timeRange{0, 155000}}}}}}
	names := map[string]identity{"S1": {Name: "写洛"}}
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var payload struct{ Input string }
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if !strings.Contains(payload.Input, "夜の山") || !strings.Contains(payload.Input, "写洛") {
			t.Error(payload.Input)
		}
		if calls == 2 {
			http.Error(w, "upstream error", 502)
			return
		}
		cue := 1
		if calls == 3 {
			cue = 101
			if !strings.Contains(payload.Input, "101〜103") || !strings.Contains(payload.Input, "99 ") {
				t.Error("lost batch context")
			}
		}
		answer := fmt.Sprintf(`{"replacements":[{"cue":%d,"from":"シャラク","to":"写洛"}],"boundaries":[]}`, cue)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "usage": map[string]int{"input_tokens": 20}, "output": []any{map[string]any{"type": "message", "content": []any{map[string]string{"type": "output_text", "text": answer}}}}})
	}))
	defer server.Close()
	generate := func() error { return proofreadChapters(context.Background(), server.URL, dir, tr, book, names, nil) }
	if err := generate(); err == nil {
		t.Fatal("expected failure")
	}
	p, err := loadProof(dir, tr, book)
	if err != nil || p.Complete || p.Next != 100 || len(p.Usage) != 1 || p.Chapters["C01"].Complete {
		t.Fatal(p.Next, p.Complete, err)
	}
	if err := generate(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_API_KEY", "")
	if err := generate(); err != nil {
		t.Fatal(err)
	}
	p, err = loadProof(dir, tr, book)
	if err != nil || !p.Complete || p.Next != 103 || len(p.Usage) != 2 || calls != 3 {
		t.Fatal(p.Next, p.Complete, err, calls)
	}
	srt, err := os.ReadFile(filepath.Join(dir, "proofread.srt"))
	if err != nil || !strings.Contains(string(srt), "写洛") {
		t.Fatal(err)
	}
	book.Chapters[0].Title = "別の章構成"
	if _, err := loadProof(dir, tr, book); err == nil {
		t.Fatal("stale chapter data accepted")
	}
}
