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
	"sync/atomic"
	"testing"
)

func TestWikiSelectionAndResume(t *testing.T) {
	dir := t.TempDir()
	entry := wikiEntry{Key: "ep:008", Title: "お正月", Episode: 8, YouTube: "example"}
	earlier := wikiEntry{Key: "ep:006", Episode: 6, YouTube: "earlier"}
	saveExampleReview(t, dir, earlier)
	path, out := filepath.Join(dir, "chapters.json"), filepath.Join(dir, "008.json")
	book := chapterCatalog{Format: chapterFormat, TranscriptID: "ep8", Complete: true, Source: source{Path: "recording #8.mp4"}}
	var quotes []topicQuote
	for i, text := range []string{"新しい車が欲しい", "大川さん、窓拭き行こう", "お年玉だ", "豆やん戻ったよ、すこちゃん"} {
		start := int64(i+1) * 10000
		quotes = append(quotes, topicQuote{timeRange{start, start + 500}, "話者", text})
	}
	book.Chapters = []chapter{{Topics: []topic{{Evidence: quotes}}}}
	if err := saveJSON(path, book); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	names := indexWikiNames([]wikiName{{Name: "大 川", Reading: "おお かわ", S2: "〇", Groups: "現在の所属"}})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input, Instructions string
			Text                struct{ Format struct{ Name string } }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if !strings.Contains(req.Input, `"大 川" "おお かわ"`) || strings.Contains(req.Input, "現在の所属") || strings.Contains(req.Instructions, "大 川") {
			t.Error("expected only roster name and reading in request data")
		}
		if !strings.Contains(req.Input, "採用文 \"電話番号の交換を快諾される\"") ||
			strings.Contains(req.Instructions, "電話番号の交換を快諾される") ||
			!strings.Contains(req.Instructions, "地の文") {
			t.Error("expected prior review as data and dialogue guidance as instructions")
		}
		var payload string
		switch calls.Add(1) {
		case 1:
			if req.Text.Format.Name != "wiki_events" || !strings.Contains(req.Instructions, wikiStyle) ||
				!strings.Contains(req.Instructions, "スコティッシュ・ホールド") {
				t.Errorf("wrong first call %q", req.Text.Format.Name)
			}
			payload = `{"events":[
				{"text":"新車を買いたい。","check":"車名は要確認。","refs":[1]},
				{"text":"窓を拭く。","check":"相手を確認。","refs":[2]},
				{"text":"お年玉をもらう。","check":"","refs":[3]},
				{"text":"豆が戻る。","check":"","refs":[4]}]}`
		case 2, 3:
			if req.Text.Format.Name != "wiki_select" || !strings.Contains(req.Input, "大川さん、窓拭き行こう") ||
				!strings.Contains(req.Input, "車名は要確認") || !strings.Contains(req.Instructions, wikiStyle) ||
				!strings.Contains(req.Instructions, "スコティッシュ・ホールド") {
				t.Errorf("missing final evidence or style: %s", req.Input)
			}
			if calls.Load() == 2 {
				// Invalid cross-row merge must leave the paid batch intact.
				payload = `{"ids":[2],"edits":[{"id":2,"text":"無効","check":"","merge":[5]}]}`
			} else {
				payload = `{"ids":[3,2],"edits":[
					{"id":2,"merge":[1],"text":"新車代を稼ぐ。大川さんと窓を拭く。","check":"金額を確認。"},
					{"id":4,"merge":[],"text":"豆やんが戻る。","check":""}]}`
			}
		default:
			t.Error("extra API call")
		}
		encoded, _ := json.Marshal(payload)
		fmt.Fprintf(w, `{"status":"completed","usage":{"input_tokens":10,"output_tokens":5},"output":[{"type":"message","content":[{"type":"output_text","text":%s}]}]}`, encoded)
	}))
	defer server.Close()
	t.Setenv("OPENAI_API_KEY", "test")
	run := func() error {
		return extractWikiEvents(context.Background(), entry, wikiInput{path: path}, out, server.URL, []wikiEntry{earlier, {Key: "ep:007", Episode: 7}, entry}, names)
	}
	if err := run(); err == nil {
		t.Fatal("invalid merge succeeded")
	}
	b, err := readWikiCatalog(out)
	if err != nil || b.Complete || b.Next != 4 || len(b.Usage) != 2 || len(b.Pool) != 4 || b.Pool[1].Text != "窓を拭く" {
		t.Fatal(b, err)
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_API_KEY", "")
	if err := run(); err != nil {
		t.Fatal(err)
	}
	b, err = readWikiCatalog(out)
	if err != nil || calls.Load() != 3 || !b.Complete || len(b.Usage) != 3 ||
		!slices.Equal(b.Selected, []int{2, 3}) || len(b.Pool) != 4 || b.Pool[3].Text != "豆やんが戻る" {
		t.Fatal(b, err)
	}
	if err := saveWikiReviews(dir, b, false); err != nil {
		t.Fatal(err)
	}
	md, err := os.ReadFile(filepath.Join(dir, "008-review.md"))
	list := string(md)
	if err != nil || strings.Count(list, "- [ ]") != 4 || !strings.Contains(list, "ID02 に ID01 を統合") ||
		!strings.Contains(list, "相手を確認。金額を確認。ID01の確認事項　車名は要確認") ||
		!strings.Contains(list, "[00:00:20 ☆ ※][ID02] 新車代を稼ぐ。大川さんと窓を拭く\n") {
		t.Fatal(list, err)
	}
	var evidence strings.Builder
	if err := writeWikiExport(&evidence, b, "review", "selected"); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"編集前　窓を拭く", "統合元　ID01", "新しい車が欲しい", "大川さん、窓拭き行こう"} {
		if !strings.Contains(evidence.String(), s) {
			t.Fatal(evidence.String())
		}
	}
	// The data stays stable through a save/load and the author retains final say.
	checked := strings.Replace(list, "- [ ] [00:00:20", "- [x] [00:00:20", 1)
	checked = strings.Replace(checked, "新車代を稼ぐ。大川さんと窓を拭く", "手直しした本文。", 1)
	if err := applyWikiChecklist(&b, checked); err != nil {
		t.Fatal(err)
	}
	var draft strings.Builder
	if err := writeWikiExport(&draft, b, "atwiki", "selected"); err != nil ||
		!strings.Contains(draft.String(), "-手直しした本文。（[[00:00:20") || strings.Contains(draft.String(), "お年玉") {
		t.Fatal(draft.String(), err)
	}
}

func saveExampleReview(t *testing.T, dir string, entry wikiEntry) string {
	t.Helper()
	b := wikiCatalog{Format: wikiFormat, Complete: true, Entry: entry, Selected: []int{1, 2}}
	for _, text := range []string{"電話番号の交換に「ぜひ」と応じる", "チョキを雇う", "仲間の近況を聞く", "非公開メモ", "「ありがとう」と返す"} {
		q := topicQuote{timeRange{1000, 2000}, "話者", "以前の発話"}
		b.Pool = append(b.Pool, wikiEvent{Text: text, Check: "要確認メモ", Evidence: []wikiEvidence{{ID: 1, topicQuote: q}}})
	}
	path := filepath.Join(dir, wikiArchiveBase(entry.Key))
	if err := saveJSON(path+".json", b); err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	if err := writeWikiExport(&buf, b, "checklist", ""); err != nil {
		t.Fatal(err)
	}
	md := strings.NewReplacer("電話番号の交換に「ぜひ」と応じる", "電話番号の交換を快諾される",
		"チョキを雇う", "わおん ちょきを雇う", "非公開メモ", "手書きの未採用メモ").Replace(buf.String())
	md = strings.Replace(md, "- [ ]", "- [x]", 3)
	md = strings.Replace(md, "- [ ] [00:00:01 ※][ID05]", "- [x] [00:00:01 ※][ID05]", 1)
	if err := os.WriteFile(path+"-review.md", []byte(md), 0600); err != nil {
		t.Fatal(err)
	}
	return md
}

func TestWikiReviewExamples(t *testing.T) {
	dir := t.TempDir()
	current := wikiEntry{Key: "ep:011:part:02", Episode: 11, YouTube: "current"}
	previous := wikiEntry{Key: "ep:011:part:01", Episode: 11, YouTube: "previous"}
	md := saveExampleReview(t, dir, previous)
	sample := func(e wikiEntry) string { return wikiReviewExamples(dir, current, []wikiEntry{e}) }
	got := sample(previous)
	for _, want := range []string{"「ぜひ」", "電話番号の交換を快諾される", "わおん ちょきを雇う", "自動推薦外から採用した出来事 \"仲間の近況を聞く\""} {
		if !strings.Contains(got, want) {
			t.Fatal(want, got)
		}
	}
	for _, hidden := range []string{"以前の発話", "メモ", "ありがとう", "https://", "cieloli-review"} {
		if strings.Contains(got, hidden) {
			t.Fatal(hidden, got)
		}
	}
	for _, e := range []wikiEntry{current, {Key: "ep:012", Episode: 12}, {Key: "ep:010", Episode: 10, YouTube: "current"}} {
		saveExampleReview(t, dir, e)
		if sample(e) != "" {
			t.Fatalf("ineligible example from %s", e.Key)
		}
	}
	mismatch := previous
	mismatch.YouTube = "replaced"
	if sample(mismatch) != "" {
		t.Fatal("used review for a different video")
	}
	for _, invalid := range []string{
		strings.ReplaceAll(md, "[x]", "[ ]"),
		strings.Replace(md, "cieloli-review", "stale", 1),
		strings.Replace(md, "[ID05]", "[ID42]", 1),
	} {
		if err := os.WriteFile(filepath.Join(dir, "011-part-01-review.md"), []byte(invalid), 0600); err != nil {
			t.Fatal(err)
		}
		if sample(previous) != "" {
			t.Fatal("leaked unverified checklist")
		}
	}
}

func TestWikiReviewExamplesDistinguishMergesAndStars(t *testing.T) {
	dir := t.TempDir()
	prev := wikiEntry{Key: "ep:023", Episode: 23}
	current := wikiEntry{Key: "ep:024", Episode: 24}
	b := wikiCatalog{Format: wikiFormat, Complete: true, Entry: prev, Selected: []int{1, 4}}
	for _, text := range []string{
		"寸劇を撮る。後で「巨大だ」と別録りする", "台詞を別録りする", "後で推薦を追加した行",
		"以前は推薦されていた行", "誘いに「ぜひ」と答える", "曲をもらい着信音にする",
	} {
		b.Pool = append(b.Pool, wikiEvent{Text: text, Evidence: []wikiEvidence{{ID: 1}}})
	}
	b.Pool[0].Merged = []int{2}
	base := filepath.Join(dir, "023")
	if err := saveJSON(base+".json", b); err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	if err := writeWikiExport(&buf, b, "checklist", ""); err != nil {
		t.Fatal(err)
	}
	md := strings.NewReplacer(
		"- [ ]", "- [x]",
		"寸劇を撮る。後で「巨大だ」と別録りする", "寸劇を撮る",
		"00:00:00][ID03]", "00:00:00 ☆][ID03]",
		"00:00:00 ☆][ID04]", "00:00:00][ID04]",
		"誘いに「ぜひ」と答える", "誘いを快諾する",
	).Replace(buf.String())
	if err := os.WriteFile(base+"-review.md", []byte(md), 0600); err != nil {
		t.Fatal(err)
	}
	got := wikiReviewExamples(dir, current, []wikiEntry{prev})
	if !strings.Contains(got, "採用文 \"誘いを快諾する\"") ||
		!strings.Contains(got, "自動推薦外から採用した出来事 \"曲をもらい着信音にする\"") {
		t.Fatal(got)
	}
}

func TestWikiSelectionTimeOrderPreservesIDs(t *testing.T) {
	event := func(ms int64, text string) wikiEvent {
		return wikiEvent{Text: text, Evidence: []wikiEvidence{{ID: 1, topicQuote: topicQuote{timeRange: timeRange{ms, ms + 100}}}}}
	}
	b := wikiCatalog{Pool: []wikiEvent{event(90000, "衣装"), event(20000, "誘い"), event(20000, "返事")}}
	input, err := wikiSelectInput(b, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	first := strings.Index(input, "ID2 00:00:20 \"誘い\"")
	second := strings.Index(input, "ID3 00:00:20 \"返事\"")
	third := strings.Index(input, "ID1 00:01:30 \"衣装\"")
	if first < 0 || first >= second || second >= third || b.Pool[0].Text != "衣装" {
		t.Fatal(input)
	}
}

func TestWikiSelectionBusyDay(t *testing.T) {
	b := wikiCatalog{Pool: make([]wikiEvent, 13)}
	s := wikiSelection{IDs: []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}, Edits: []wikiEdit{}}
	if err := s.apply(&b); err != nil || len(b.Selected) != 12 {
		t.Fatal(err, b.Selected)
	}
	s.IDs = append(s.IDs, 13)
	if err := s.apply(&b); err == nil || len(b.Selected) != 12 {
		t.Fatal("accepted more than 12 recommendations")
	}
}

func TestWikiMergedRetellingKeepsItsOwnScene(t *testing.T) {
	b := wikiCatalog{Format: wikiFormat, Complete: true, Pool: []wikiEvent{
		{Text: "分身が走り出す", Evidence: []wikiEvidence{{ID: 1, topicQuote: topicQuote{timeRange: timeRange{2362000, 2363000}}}}},
		{Text: "分身が人を襲う", Evidence: []wikiEvidence{{ID: 2, topicQuote: topicQuote{timeRange: timeRange{8563000, 8564000}}}}},
	}}
	plan := wikiSelection{IDs: []int{1}, Edits: []wikiEdit{
		{ID: 1, Merge: []int{2}, Text: "分身が走り出して人を襲う。後で仲間が一件を振り返る"},
		{ID: 2, Merge: []int{}, Text: "仲間が分身の襲撃を振り返る"},
	}}
	if err := plan.apply(&b); err != nil {
		t.Fatal(err)
	}
	var md strings.Builder
	if err := writeWikiExport(&md, b, "checklist", ""); err != nil {
		t.Fatal(err)
	}
	want := "- [ ] [00:39:22 ☆][ID01] " + plan.Edits[0].Text + "\n- [ ] [02:22:43][ID02] " + plan.Edits[1].Text
	if !strings.Contains(md.String(), want) || b.Pool[1].Original != "分身が人を襲う" {
		t.Fatal(md.String(), b.Pool[1])
	}
}

func TestWikiMergeOutsideRecommendations(t *testing.T) {
	// Episode 76 included a merge into ID11 without recommending ID11.
	// Reviewers can still choose the combined row or the original scene.
	for _, ids := range [][]int{{1}, {1, 3}, {}} {
		b := wikiCatalog{Format: wikiFormat, Complete: true}
		for i, row := range []struct{ text, quote string }{
			{"ライブを見る", "ライブ"}, {"ドライブに誘われる", "行こう"}, {"車から降りる", "降りて"},
		} {
			start := int64(i+1) * 1000
			q := topicQuote{timeRange{start, start + 500}, "話者", row.quote}
			b.Pool = append(b.Pool, wikiEvent{Text: row.text, Evidence: []wikiEvidence{{ID: i + 1, topicQuote: q}}})
		}
		plan := wikiSelection{IDs: ids, Edits: []wikiEdit{
			{ID: 2, Merge: []int{3}, Text: "ドライブに誘われ、途中で車を降りる"},
			{ID: 3, Merge: []int{}, Text: "促されて車を降りる", Check: "場所を確認"},
		}}
		if err := plan.apply(&b); err != nil {
			t.Fatal(ids, err)
		}
		if !slices.Equal(b.Selected, ids) || !slices.Equal(b.Pool[1].Merged, []int{3}) ||
			b.Pool[1].Check != "ID03の確認事項　場所を確認" || b.Pool[2].Text != "促されて車を降りる" {
			t.Fatal(ids, b)
		}
		var list, all, selected strings.Builder
		if err := writeWikiExport(&list, b, "checklist", ""); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(list.String(), "[00:00:02 ※][ID02] "+plan.Edits[0].Text) ||
			!strings.Contains(list.String(), "ID02 に ID03 を統合") ||
			strings.Contains(list.String(), "[00:00:03 ☆ ※][ID03]") != slices.Contains(ids, 3) {
			t.Fatal(list.String())
		}
		if err := writeWikiExport(&all, b, "review", "2"); err != nil ||
			!strings.Contains(all.String(), "編集前　ドライブに誘われる") ||
			!strings.Contains(all.String(), "「行こう」") || !strings.Contains(all.String(), "「降りて」") {
			t.Fatal(all.String(), err)
		}
		if err := writeWikiExport(&selected, b, "atwiki", "selected"); err != nil ||
			strings.Contains(selected.String(), plan.Edits[0].Text) {
			t.Fatal(selected.String(), err)
		}
	}
}

func TestWikiInvalidEditsAreAtomic(t *testing.T) {
	edit := func(id int, merged ...int) wikiEdit {
		return wikiEdit{ID: id, Text: "編集済み", Merge: append([]int{}, merged...)}
	}
	for name, s := range map[string]wikiSelection{
		"empty text":          {[]int{1}, []wikiEdit{{ID: 1, Text: " 。 ", Merge: []int{}}}},
		"unknown":             {[]int{1}, []wikiEdit{edit(1), edit(4)}},
		"repeated":            {[]int{1}, []wikiEdit{edit(1), edit(1)}},
		"self":                {[]int{1}, []wikiEdit{edit(1, 1)}},
		"twice":               {[]int{1}, []wikiEdit{edit(1, 2, 2)}},
		"two groups":          {[]int{1, 2}, []wikiEdit{edit(1, 3), edit(2, 3)}},
		"both selected":       {[]int{1, 2}, []wikiEdit{edit(1, 2)}},
		"unselected self":     {[]int{1}, []wikiEdit{edit(2, 2)}},
		"unselected unknown":  {[]int{1}, []wikiEdit{edit(2, 4)}},
		"unselected conflict": {[]int{1}, []wikiEdit{edit(1, 3), edit(2, 3)}},
		"chain":               {[]int{1}, []wikiEdit{edit(1, 2), edit(2, 3)}},
		"cycle":               {[]int{1}, []wikiEdit{edit(2, 3), edit(3, 2)}},
		"partial":             {IDs: []int{1}},
	} {
		b := wikiCatalog{Pool: []wikiEvent{{Text: "元1"}, {Text: "元2"}, {Text: "元3"}}}
		before, _ := json.Marshal(b)
		err := s.apply(&b)
		after, _ := json.Marshal(b)
		if err == nil || string(before) != string(after) {
			t.Errorf("%s: %+v %v", name, b, err)
		}
	}
}

func TestWikiNeighborReferences(t *testing.T) {
	dir := t.TempDir()
	older := wikiEntry{Key: "ep:001:part:01", Episode: 1}
	prev := wikiEntry{Key: "ep:001:part:02", Episode: 1, YouTube: "previous"}
	now := wikiEntry{Key: "ep:002", Episode: 2}
	next := wikiEntry{Key: "ep:002.5", Episode: 2.5}
	entries := []wikiEntry{next, older, now, prev}
	if got := wikiNeighbors(entries, now); !slices.Equal(got, []wikiEntry{prev, next}) {
		t.Fatal(got)
	}
	for _, e := range []wikiEntry{prev, next} {
		b := wikiCatalog{Format: wikiFormat, Entry: e, Complete: true, Selected: []int{1},
			Pool: []wikiEvent{
				{Text: "推薦" + e.Key, Check: "私的な確認事項", Evidence: []wikiEvidence{{ID: 1}}},
				{Text: "個人メモ", Evidence: []wikiEvidence{{ID: 2}}},
			}}
		base := filepath.Join(dir, wikiArchiveBase(e.Key))
		if err := saveJSON(base+".json", b); err != nil {
			t.Fatal(err)
		}
		var buf strings.Builder
		if err := writeWikiExport(&buf, b, "checklist", ""); err != nil {
			t.Fatal(err)
		}
		md := buf.String()
		if e == prev {
			md = strings.Replace(md, "- [ ]", "- [x]", 1)
			md = strings.Replace(md, "推薦"+e.Key, "昇進の打診を受ける", 1)
		}
		if err := os.WriteFile(base+"-review.md", []byte(md), 0600); err != nil {
			t.Fatal(err)
		}
	}
	input, err := wikiSelectInput(wikiCatalog{Entry: now}, dir, entries)
	if err != nil || !strings.Contains(input, "チェック済み") || !strings.Contains(input, "昇進の打診を受ける") ||
		!strings.Contains(input, "未確認の自動推薦") || !strings.Contains(input, "推薦ep:002.5") ||
		strings.Contains(input, "推薦ep:001") || strings.Contains(input, "私的") || strings.Contains(input, "個人メモ") || strings.Contains(input, "https://") {
		t.Fatal(input, err)
	}
	prev.YouTube = "different"
	if got := wikiReference(dir, prev); got != "" {
		t.Fatal(got)
	}
}
