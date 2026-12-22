package main

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWikiChecklist(t *testing.T) {
	dir := t.TempDir()
	jsonPath := filepath.Join(dir, "002.json")
	mdPath := filepath.Join(dir, "002-review.md")
	event := func(start int64, text, check string) wikiEvent {
		q := topicQuote{timeRange{start, start + 500}, "話者", "根拠の発話"}
		return wikiEvent{Text: text, Check: check, Evidence: []wikiEvidence{{ID: 1, topicQuote: q}}}
	}
	b := wikiCatalog{
		Format: wikiFormat, Complete: true,
		Entry: wikiEntry{Key: "ep:002", Episode: 2, Title: "配信", Date: "2025/12/24", YouTube: "OnUHNnHFnHA"},
		Pool: []wikiEvent{
			event(90000, "後半。", ""),
			event(12000, "前半。", "名前を確認"),
			event(40000, "推薦のみ。", ""),
		},
		Selected: []int{2, 3},
	}
	if err := saveJSON(jsonPath, b); err != nil {
		t.Fatal(err)
	}
	export := func(args ...string) (string, error) {
		var buf strings.Builder
		err := wikiExportCommand(flag.NewFlagSet("wiki-export", flag.ContinueOnError), args, &buf)
		return buf.String(), err
	}
	list, err := export("-format", "checklist", jsonPath)
	first := "- [ ] [00:00:12 ☆ ※][ID02] 前半。"
	if err != nil || !strings.Contains(list, first+"\n- [ ] [00:00:40 ☆][ID03] 推薦のみ。\n- [ ] [00:01:30][ID01] 後半。") ||
		!strings.Contains(list, "名前を確認") || !strings.Contains(list, "[ID02]: https://www.youtube.com/watch?v=OnUHNnHFnHA&t=12s") {
		t.Fatal(list, err)
	}
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(mdPath, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	edited := strings.Replace(list, first, "- [x] [00:00:12 ☆ ※][ID02] 修正した[前半]。", 1)
	edited = strings.Replace(edited, "- [ ] [00:01:30]", "- [X] [00:01:30]", 1)
	edited = strings.ReplaceAll(edited, "OnUHNnHFnHA", "unknown")
	write(strings.ReplaceAll(edited, "\n", "\r\n"))
	got, err := export(mdPath)
	want := "#region(2025/12/24　#2　配信)&bold(){2025/12/24　#2　配信}\n" +
		"-修正した［前半］。（[[00:00:12>>https://www.youtube.com/watch?v=OnUHNnHFnHA&t=12s]]）\n" +
		"-後半。（[[00:01:30>>https://www.youtube.com/watch?v=OnUHNnHFnHA&t=90s]]）\n#endregion\n"
	if err != nil || got != want {
		t.Fatal(got, err)
	}
	if again, err := export("-format", "checklist", jsonPath); err != nil || again != list {
		t.Fatal("export modified original", err)
	}
	if _, err := export("-pick", "selected", mdPath); err == nil {
		t.Fatal("accepted competing selections")
	}
	// The visible time determines both ordering and the link. Ignore stale
	// link definitions, including a different video ID in the Markdown.
	moved := strings.Replace(edited, "00:01:30", "00:00:00", 1)
	moved = strings.Replace(moved, "00:00:12", "00:21:50", 1)
	write(moved)
	got, err = export(mdPath)
	want = "#region(2025/12/24　#2　配信)&bold(){2025/12/24　#2　配信}\n" +
		"-後半。（[[00:00:00>>https://www.youtube.com/watch?v=OnUHNnHFnHA&t=0s]]）\n" +
		"-修正した［前半］。（[[00:21:50>>https://www.youtube.com/watch?v=OnUHNnHFnHA&t=1310s]]）\n#endregion\n"
	if err != nil || got != want {
		t.Fatal(got, err)
	}
	original, reviewed := wikiReviewPair(dir, b.Entry)
	if !reviewed.Complete || original.Pool[1].Text != "前半。" || original.Pool[1].reviewStart != nil ||
		reviewed.Pool[1].Evidence[0].Start != 12000 || reviewed.Pool[1].reviewStart == nil || *reviewed.Pool[1].reviewStart != 1310000 {
		t.Fatal("review time must not change the source or the original candidate")
	}
	if again, err := export("-format", "checklist", jsonPath); err != nil || again != list {
		t.Fatal("time override changed original", err)
	}
	for name, text := range map[string]string{
		"no check":  list,
		"duplicate": edited + "\n" + first,
		"unknown":   strings.Replace(edited, "[ID02]", "[ID42]", 1),
		"seconds":   strings.Replace(edited, "00:00:12", "00:00:60", 1),
		"minutes":   strings.Replace(edited, "00:00:12", "00:60:12", 1),
		"overflow":  strings.Replace(edited, "00:00:12", "99999999999999999999:01:02", 1),
		"malformed": strings.Replace(edited, "00:00:12", "0:2", 1),
		"missing":   strings.Replace(edited, "- [X] [00:01:30][ID01] 後半。", "", 1),
		"bad mark":  strings.Replace(edited, "- [x]", "- [?]", 1),
		"wrapped":   strings.Replace(edited, "修正した", "修正\nした", 1),
		"empty":     strings.Replace(edited, "修正した[前半]。", "", 1),
	} {
		write(text)
		if got, err := export(mdPath); err == nil || got != "" {
			t.Errorf("%s: got %q, err %v", name, got, err)
		}
	}
	write(edited)
	b.Pool[1].Text = "別の抽出結果"
	if err := saveJSON(jsonPath, b); err != nil {
		t.Fatal(err)
	}
	if got, err := export(mdPath); err == nil || got != "" {
		t.Fatal("accepted stale candidates", got, err)
	}
}

func TestWikiMonthlyReviews(t *testing.T) {
	dir := t.TempDir()
	review := func(name, date string) string {
		t.Helper()
		base := filepath.Join(dir, name)
		b := wikiCatalog{
			Format: wikiFormat, Complete: true,
			Entry: wikiEntry{Title: name, Date: date},
			Pool:  []wikiEvent{{Text: "本文", Evidence: []wikiEvidence{{ID: 1}}}},
		}
		if err := saveJSON(base+".json", b); err != nil {
			t.Fatal(err)
		}
		var md strings.Builder
		if err := writeWikiExport(&md, b, "checklist", ""); err != nil {
			t.Fatal(err)
		}
		path := base + "-review.md"
		if err := os.WriteFile(path, []byte(strings.Replace(md.String(), "[ ]", "[x]", 1)), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	jan := review("新年", "2026/01/01")
	args := []string{
		review("未定", "yyyy/mm/dd"), review("分割①", "2026/01/09"),
		review("年末", "2025/12/31"), jan, review("分割②", "2026/01/09"),
	}
	var buf strings.Builder
	if err := wikiExportCommand(flag.NewFlagSet("export", flag.ContinueOnError), args, &buf); err != nil {
		t.Fatal(err)
	}
	want := `**Season2のできごと
#region(2025年12月)&bold(){2025年12月}
#region(2025/12/31　年末)&bold(){2025/12/31　年末}
-本文
#endregion
#endregion
#region(2026年1月)&bold(){2026年1月}
#region(2026/01/01　新年)&bold(){2026/01/01　新年}
-本文
#endregion
#region(2026/01/09　分割①)&bold(){2026/01/09　分割①}
-本文
#endregion
#region(2026/01/09　分割②)&bold(){2026/01/09　分割②}
-本文
#endregion
#endregion
#region(配信日要確認　未定)&bold(){配信日要確認　未定}
-本文
#endregion
`
	if buf.String() != want {
		t.Fatalf("unexpected monthly export:\n%s", buf.String())
	}
	buf.Reset()
	if err := os.WriteFile(jan, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := wikiExportCommand(flag.NewFlagSet("export", flag.ContinueOnError), args, &buf); err == nil || buf.Len() != 0 {
		t.Fatalf("invalid review produced %q, err %v", buf.String(), err)
	}
}

func TestWikiExportLedgerDates(t *testing.T) {
	t.Chdir(t.TempDir())
	export := func(args ...string) string {
		t.Helper()
		var buf strings.Builder
		if err := wikiExportCommand(flag.NewFlagSet("wiki-export", flag.ContinueOnError), args, &buf); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	first := wikiEntry{Key: "ep:011:part:01", Episode: 11, Date: "yyyy/mm/dd", Title: "前半", YouTube: "video1"}
	second := wikiEntry{Key: "ep:011:part:02", Episode: 11, Date: "2025/12/30", Title: "後半", YouTube: "video2"}
	for _, e := range []wikiEntry{first, second} {
		b := wikiCatalog{
			Format: wikiFormat, Complete: true, Entry: e,
			Pool: []wikiEvent{{Text: "原案", Evidence: []wikiEvidence{{ID: 1}}}},
		}
		if err := saveJSON(e.Title+".json", b); err != nil {
			t.Fatal(err)
		}
		list := export("-format", "checklist", e.Title+".json")
		list = strings.Replace(list, "- [ ] [00:00:00][ID01] 原案", "- [x] [00:00:10][ID01] 手直し", 1)
		if err := os.WriteFile(e.Title+"-review.md", []byte(list), 0600); err != nil {
			t.Fatal(err)
		}
	}
	save := func(path string, entries ...wikiEntry) {
		t.Helper()
		if err := saveJSON(path, map[string]any{"entries": entries}); err != nil {
			t.Fatal(err)
		}
	}
	first.Date, second.Date = "2025/12/31", "2026/01/01"
	save("cielolivt-streams.json", second, first)
	got := export("後半-review.md", "前半-review.md")
	want := `**Season2のできごと
#region(2025年12月)&bold(){2025年12月}
#region(2025/12/31　#11　前半)&bold(){2025/12/31　#11　前半}
-手直し（[[00:00:10>>https://www.youtube.com/watch?v=video1&t=10s]]）
#endregion
#endregion
#region(2026年1月)&bold(){2026年1月}
#region(2026/01/01　#11　後半)&bold(){2026/01/01　#11　後半}
-手直し（[[00:00:10>>https://www.youtube.com/watch?v=video2&t=10s]]）
#endregion
#endregion
`
	if got != want {
		t.Fatal(got)
	}
	for _, args := range [][]string{
		{"前半-review.md"}, {"前半.json"}, {"-format", "atwiki", "-pick", "1", "前半.json"},
	} {
		if s := export(args...); !strings.Contains(s, "2025/12/31　#11　前半") {
			t.Fatal(s)
		}
	}
	// A newly rendered checklist must still validate against the unchanged
	// catalog, even if the ledger is corrected again before publication.
	list := export("-format", "checklist", "前半.json")
	if !strings.HasPrefix(list, "# 2025/12/31") {
		t.Fatal(list)
	}
	if err := os.WriteFile("前半-review.md", []byte(strings.Replace(list, "[ ]", "[x]", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	first.Date = "2026/01/02"
	save("other.json", first)
	if s := export("-state", "other.json", "前半-review.md"); !strings.Contains(s, "2026/01/02　#11") {
		t.Fatal(s)
	}
	b, err := readWikiCatalog("前半.json")
	if err != nil || b.Entry.Date != "yyyy/mm/dd" {
		t.Fatal(b.Entry, err)
	}
	for _, e := range []wikiEntry{
		first,
		{Key: second.Key, Date: "yyyy/mm/dd"},
		{Key: second.Key, Date: "2026/02/30"},
		{Key: second.Key, Date: "2026/02/01", YouTube: "different"},
	} {
		save("other.json", e)
		if s := export("-state", "other.json", "後半-review.md"); !strings.Contains(s, "2025/12/30　#11") {
			t.Fatal(e, s)
		}
	}
	save("duplicate.json", first, first)
	for _, path := range []string{"missing.json", "duplicate.json"} {
		var buf strings.Builder
		args := []string{"-state", path, "前半-review.md"}
		if err := wikiExportCommand(flag.NewFlagSet("wiki-export", flag.ContinueOnError), args, &buf); err == nil || buf.Len() != 0 {
			t.Fatalf("invalid ledger %s: %q, %v", path, buf.String(), err)
		}
	}
}
