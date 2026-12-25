package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWikiEvidenceAndResume(t *testing.T) {
	dir := t.TempDir()
	ledger, bookPath, out := filepath.Join(dir, "state.json"), filepath.Join(dir, "chapters.json"), filepath.Join(dir, "events.json")
	entry := wikiEntry{Key: "ep:001:part:02", Episode: 1, Date: "yyyy/mm/dd", Title: "配信②", YouTube: "example"}
	if err := saveJSON(ledger, map[string]any{"entries": []wikiEntry{entry}}); err != nil {
		t.Fatal(err)
	}
	book := chapterCatalog{Format: chapterFormat, TranscriptID: "stream1", Complete: true, Source: source{Path: "recording #1.mp4"}}
	for i, start := range []int64{55000, 95 * 60000} {
		q := topicQuote{timeRange{start, start + 3000}, "話者", "発話" + fmt.Sprint(i+1)}
		book.Chapters = append(book.Chapters, chapter{Title: "章", Topics: []topic{{Title: "話題", Evidence: []topicQuote{q}}}})
	}
	if err := saveJSON(bookPath, book); err != nil {
		t.Fatal(err)
	}
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var req struct{ Input string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		want := 2
		if calls == 1 {
			want = 1
		}
		if !strings.Contains(req.Input, fmt.Sprintf("%d 話者 発話%d", want, want)) {
			t.Errorf("request %d: %s", calls, req.Input)
		}
		ref := want
		if calls == 2 {
			ref = 1
		} // A hallucinated reference into the previous batch.
		payload := fmt.Sprintf(`{"events":[{"text":"できごと%d","check":"","refs":[%d]}]}`, want, ref)
		fmt.Fprintf(w, `{"status":"completed","usage":{"input_tokens":10,"output_tokens":5},"output":[{"type":"message","content":[{"type":"output_text","text":%q}]}]}`, payload)
	}))
	defer server.Close()
	t.Setenv("OPENAI_API_KEY", "test")
	run := func() error {
		return wikiEventsCommand(context.Background(), flag.NewFlagSet("events", flag.ContinueOnError), []string{"-state", ledger, "-entry", entry.Key, "-out", out, bookPath}, server.URL)
	}
	if err := run(); err == nil {
		t.Fatal("accepted evidence from another batch")
	}
	saved, err := readWikiCatalog(out)
	if err != nil || saved.Next != 1 || saved.Complete || len(saved.Usage) != 2 || len(saved.Pool) != 1 ||
		len(saved.Rejected) != 1 || saved.Rejected[0].FirstRow != 2 || saved.Rejected[0].Item.Refs[0] != 1 {
		t.Fatal("failed batch lost its diagnostics or advanced the checkpoint", saved, err)
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_API_KEY", "")
	if err := run(); err != nil {
		t.Fatal(err)
	}
	var b wikiCatalog
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &b); err != nil {
		t.Fatal(err)
	}
	if calls != 3 || !b.Complete || len(b.Usage) != 3 || len(b.Rejected) != 0 || len(b.Pool) != 2 || b.Pool[1].Evidence[0].Start != 95*60000 {
		t.Fatalf("calls=%d, catalog %+v", calls, b)
	}
	var buf bytes.Buffer
	export := func(args ...string) error {
		return wikiExportCommand(flag.NewFlagSet("export", flag.ContinueOnError), append(args, out), &buf)
	}
	if err := export("-format", "atwiki"); err == nil {
		t.Fatal("atwiki requires an explicit selection")
	}
	if err := export("-format", "atwiki", "-pick", "2"); err != nil {
		t.Fatal(err)
	}
	s := buf.String()
	if !strings.Contains(s, "配信日要確認") || !strings.Contains(s, "example&t=5700s") || strings.Contains(s, "できごと1") {
		t.Fatalf("wrong selected event or time: %s", s)
	}
}

func TestWikiRejectsAnotherPartBeforeExtraction(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "chapters.json")
	entry := wikiEntry{Key: "ep:001:part:02", Episode: 1, YouTube: "KjVog-RrBL4"}
	for _, name := range []string{"配信① #1 [OmjbuGKVcfI].mka", "配信 #1.5.mp4"} {
		book := chapterCatalog{Format: chapterFormat, TranscriptID: "stream1", Complete: true, Source: source{Path: name}}
		q := topicQuote{timeRange{0, 1000}, "話者", "発話"}
		book.Chapters = []chapter{{Topics: []topic{{Evidence: []topicQuote{q}}}}}
		if err := saveJSON(path, book); err != nil {
			t.Fatal(err)
		}
		err := extractWikiEvents(context.Background(), entry, wikiInput{path: path}, filepath.Join(dir, "events.json"), "", nil, nil)
		if err == nil || !strings.Contains(err.Error(), "does not match ledger entry") {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestWikiResponseConstraints(t *testing.T) {
	type schema struct {
		Properties                                      map[string]*schema
		Items                                           *schema
		Minimum, Maximum, MinItems, MaxItems, MinLength int
		Pattern                                         string
	}
	var s schema
	if err := json.Unmarshal([]byte(wikiSchema(2865, 5012)), &s); err != nil {
		t.Fatal(err)
	}
	events := s.Properties["events"]
	text := events.Items.Properties["text"]
	refs := events.Items.Properties["refs"]
	if events.MaxItems != 6 || text.MinLength != 1 || text.Pattern == "" || refs.MinItems != 1 || refs.MaxItems != 4 ||
		refs.Items.Minimum != 2866 || refs.Items.Maximum != 5012 {
		t.Fatal("incorrect event constraints", wikiSchema(2865, 5012))
	}
	if err := json.Unmarshal([]byte(wikiSelectSchema(42)), &s); err != nil {
		t.Fatal(err)
	}
	if ids := s.Properties["ids"]; ids.MaxItems != 12 || ids.Items.Minimum != 1 || ids.Items.Maximum != 42 {
		t.Fatal("incorrect selection constraints", wikiSelectSchema(42))
	}
	edits := s.Properties["edits"]
	if edits == nil || edits.MaxItems != 42 {
		t.Fatal("missing edit plan", wikiSelectSchema(42))
	}
	props := edits.Items.Properties
	if props["id"].Minimum != 1 || props["id"].Maximum != 42 || props["merge"].MaxItems != 41 ||
		props["merge"].Items.Maximum != 42 || props["text"].MinLength != 1 || props["check"] == nil {
		t.Fatal("incorrect edit constraints", wikiSelectSchema(42))
	}
}

func TestWikiBatchTimeHintsKeepRowsAndBoundaries(t *testing.T) {
	lines := []wikiLine{
		{Quote: topicQuote{timeRange{0, 1000}, "A", "誘い"}},
		{Quote: topicQuote{timeRange{2000, 3000}, "A", "返事"}},
		{Quote: topicQuote{timeRange{70000, 370000}, "B", "次の場面"}},
		{Quote: topicQuote{timeRange{371000, 372000}, "B", "続き"}},
	}
	input, end := wikiBatch(lines, 0, false)
	if end != len(lines) || input != "-- 00:00:00 --\n1 A 誘い\n2 A 返事\n-- 00:01:10 --\n3 B 次の場面\n-- 00:06:11 --\n4 B 続き\n" {
		t.Fatal(end, input)
	}
	// The first row has 99,999 bytes excluding its time marker.
	lines[0].Quote.Text = strings.Repeat("a", 99999-len("1 A \n"))
	if _, end := wikiBatch(lines, 0, false); end != 2 {
		t.Fatal("extra batch caused by time marker", end)
	}
}

func TestWikiSpellingHints(t *testing.T) {
	if got := wikiWithSpellings("指示", "二人で窓拭きに行く"); got != "指示" {
		t.Fatal(got)
	}
	got := wikiWithSpellings("指示", "B M C の社長、台風捨て山、タイフーン、すこちゃんからお誘い")
	if !strings.Contains(got, "にしのん") || strings.Count(got, "タイフーン捨山") != 1 ||
		!strings.Contains(got, "スコティッシュ・ホールド") || strings.Contains(got, "ライトスターボーイ") {
		t.Fatal(got)
	}
}

func TestWikiReviewedSpellings(t *testing.T) {
	for _, tc := range []struct{ clue, want string }{
		{"枝豆門に車を渡す", "えだまめもん"},
		{"窓拭きの挨拶をトミーに教える", "トミー ブラウン"},
		{"ミスターホロンのリハーサル", "高橋滅論"},
		{"渡り堂リーさんお願いします", "渡戸リー"},
		{"森るるんちゃんが開店", "森るんるん"},
		{"センターの桜宮重曹です", "桜宮 十三"},
		{"ダイオさんに謝る", "堕夜 だよ"},
		{"陽光炉に集合", "溶鉱炉"},
		{"トレンディーの話を陳さんから聞く", "Lv.1 チンピラ"},
	} {
		got := wikiWithSpellings("", tc.clue+"\n"+tc.clue)
		if strings.Count(got, tc.want) != 1 {
			t.Errorf("%q: %q", tc.clue, got)
		}
	}
	// Calls from unrelated scenes, chapter titles and inferred speaker names
	// must not disambiguate a person in this scene.
	lines := []wikiLine{
		{Hint: "トレンディ", Quote: topicQuote{Speaker: "枝豆門", Text: "チンさんとたけし"}},
		{Quote: topicQuote{Text: "トレンディの報酬を受け取る"}},
	}
	if got := wikiWithSpellings("", strings.Join(wikiUtterances(lines), "\n")); got != "" {
		t.Fatal(got)
	}
	pool := []wikiEvent{
		{Text: "チンさんとたけし", Evidence: []wikiEvidence{{topicQuote: topicQuote{Speaker: "トレンディ"}}}},
		{Text: "トレンディの経理を任される"},
		{Text: "ヒロシと高橋とトミーに会う"},
	}
	if got := wikiSelectionInstructions(pool); got != wikiSelectInstructions {
		t.Fatal("used a name from an unrelated scene")
	}
	pool = append(pool, wikiEvent{Text: "トレンディの報酬を立て替える", Evidence: []wikiEvidence{{topicQuote: topicQuote{Text: "たけし"}}}},
		wikiEvent{Text: "謝罪代行の面接", Check: "ヒロシとあげころちゃんの表記を確認"})
	got := wikiSelectionInstructions(pool)
	for _, want := range []string{"剛力 たけし", "亀山ヒロ", "揚物 ころも"} {
		if !strings.Contains(got, want) {
			t.Error("missing hint", want)
		}
	}
}

func TestWikiMixedBatch(t *testing.T) {
	lines := make([]wikiLine, 6)
	for i := range lines {
		lines[i].Quote.Text = fmt.Sprint(i + 1)
	}
	a := wikiResponse{Events: []wikiCandidate{
		{Text: "本文", Refs: []int{4, 4, 4, 3, 4}},
		{Text: "　 ", Refs: []int{2}},
		{Text: "根拠なし"},
		{Text: "区間外", Refs: []int{2, 1}},
		{Text: "多数", Check: "人名要確認", Refs: []int{6, 6, 5, 3, 4, 2}},
	}}
	good, rejected, err := a.grounded(lines, 1, 6)
	if err != nil || len(good) != 2 || len(rejected) != 3 {
		t.Fatal(good, rejected, err)
	}
	if got := good[0].Evidence; len(got) != 2 || got[0].ID != 3 || got[1].ID != 4 || good[0].Check != "" {
		t.Fatal("invalid deduplication", good[0])
	}
	if got := good[1].Evidence; len(got) != 4 || got[0].ID != 3 || got[3].ID != 6 ||
		!strings.Contains(good[1].Check, "人名要確認") || !strings.Contains(good[1].Check, "先頭4件") {
		t.Fatal("wrong evidence priority", good[1])
	}
	for i, item := range rejected {
		if item.FirstRow != 2 || item.LastRow != 6 || item.Number != i+2 || item.Reason == "" {
			t.Fatal(item)
		}
	}
	b := wikiCatalog{Format: wikiFormat, Complete: true, Pool: good, Rejected: rejected}
	var review, draft bytes.Buffer
	if err := writeWikiExport(&review, b, "review", ""); err != nil {
		t.Fatal(err)
	}
	if err := writeWikiExport(&draft, b, "atwiki", "1,2"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(review.String(), "本文が空") || !strings.Contains(review.String(), "発話番号がありません") ||
		strings.Contains(draft.String(), "保留") || strings.Contains(draft.String(), "根拠なし") || !strings.Contains(draft.String(), "本文") {
		t.Fatal(review.String(), draft.String())
	}
	if events, rejected, err := (wikiResponse{Events: []wikiCandidate{}}).grounded(lines, 1, 6); err != nil || len(events)+len(rejected) != 0 {
		t.Fatal("an intentionally empty batch must still be valid", err)
	}
}

func TestWikiBatchSpeakerLegend(t *testing.T) {
	lines := []wikiLine{
		{Quote: topicQuote{timeRange{200, 400}, "話者A", "あ"}},
		{Quote: topicQuote{timeRange{500, 1000}, "話者A", "い"}},
		{Quote: topicQuote{timeRange{95 * 60000, 96 * 60000}, "話者B", "う"}},
	}
	input, end := wikiBatch(lines, 0, true)
	if end != 2 || strings.Count(input, "話者A") != 1 || !strings.Contains(input, "2 @1 い") || strings.Contains(input, "話者B") {
		t.Fatal(end, input)
	}
	input, end = wikiBatch(lines, end, true)
	if end != 3 || !strings.Contains(input, "@1 話者B") || !strings.Contains(input, "3 @1 う") {
		t.Fatal(end, input)
	}
}
