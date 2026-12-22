package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

func wikiPlayback(e wikiEntry, ms int64) string {
	sec := max(int64(0), ms/1000)
	if e.YouTube != "" {
		return fmt.Sprintf("https://www.youtube.com/watch?v=%s&t=%ds", url.QueryEscape(e.YouTube), sec)
	}
	if e.Twitch != "" {
		return fmt.Sprintf("https://www.twitch.tv/videos/%s?t=%dh%dm%ds", url.PathEscape(e.Twitch), sec/3600, sec/60%60, sec%60)
	}
	return ""
}

func wikiPlain(s string) string {
	return strings.NewReplacer("[", "［", "]", "］", "|", "｜", "&", "＆", "{", "｛", "}", "｝", "\r", " ", "\n", " ").Replace(s)
}

func wikiIDList(ids []int) string {
	var labels []string
	for _, id := range ids {
		labels = append(labels, fmt.Sprintf("ID%02d", id))
	}
	return strings.Join(labels, "、")
}

// The representative row keeps its playback link. The evidence view also
// includes every contributing quote, once, in the order it was spoken.
func wikiReviewEvidence(pool []wikiEvent, e wikiEvent) []wikiEvidence {
	if len(e.Merged) == 0 {
		return e.Evidence
	}
	rows := slices.Clone(e.Evidence)
	for _, id := range e.Merged {
		rows = append(rows, pool[id-1].Evidence...)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	return slices.CompactFunc(rows, func(a, b wikiEvidence) bool { return a.ID == b.ID })
}

func wikiExportCommand(f *flag.FlagSet, args []string, w io.Writer) error {
	format := f.String("format", "", "review (full evidence), checklist, or atwiki (default for -review.md)")
	pick := f.String("pick", "", "candidate IDs, comma-separated; selected uses automatic shortlist")
	state := f.String("state", "", "stream ledger for dates (default cielolivt-streams.json if present)")
	if err := f.Parse(args); err != nil {
		return err
	}
	ledger, err := loadWikiExportLedger(*state)
	if err != nil {
		return err
	}
	path := f.Arg(0)
	if strings.HasSuffix(path, "-review.md") {
		if *pick != "" || (*format != "" && *format != "atwiki") {
			return errors.New("チェックリストからの出力は atwiki 形式のみです。採用する行は Markdown で選んでください")
		}
		return exportWikiReviews(w, f.Args(), ledger)
	}
	if f.NArg() != 1 {
		return errors.New("usage: wiki-export [-state FILE] [-format review|checklist|atwiki] [-pick 1,3] EVENTS.json | wiki-export [-state FILE] EP-review.md [EP-review.md ...]")
	}
	if *format == "" {
		*format = "review"
	}
	if *format != "review" && *format != "atwiki" && *format != "checklist" {
		return fmt.Errorf("unknown wiki-export format %q", *format)
	}
	if *format == "checklist" && *pick != "" {
		return errors.New("チェックリストには全候補を含めるため -pick は指定できません")
	}
	b, err := readWikiCatalog(path)
	if err != nil {
		return err
	}
	return writeDatedWikiExport(w, b, *format, *pick, ledger.date(b.Entry))
}

type wikiExportLedger map[string]wikiEntry

func loadWikiExportLedger(path string) (wikiExportLedger, error) {
	optional := path == ""
	if optional {
		path = "cielolivt-streams.json"
	}
	entries, err := wikiEntries(path)
	if optional && errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("配信台帳 %s: %w", path, err)
	}
	ledger := make(wikiExportLedger, len(entries))
	for _, e := range entries {
		if e.Key == "" {
			continue
		}
		if _, exists := ledger[e.Key]; exists {
			return nil, fmt.Errorf("配信台帳 %s でキーが重複しています: %s", path, e.Key)
		}
		ledger[e.Key] = e
	}
	return ledger, nil
}

// An episode may span several recordings. Use the exact part key and
// never borrow a date across conflicting video IDs.
func (l wikiExportLedger) date(saved wikiEntry) string {
	current, ok := l[saved.Key]
	if !ok || (saved.YouTube != "" && current.YouTube != "" && saved.YouTube != current.YouTube) ||
		(saved.Twitch != "" && current.Twitch != "" && saved.Twitch != current.Twitch) {
		return saved.Date
	}
	if _, err := time.Parse("2006/01/02", current.Date); err != nil {
		return saved.Date
	}
	return current.Date
}

func wikiRegion(title string) string {
	heading := strings.NewReplacer("(", "（", ")", "）", ",", "，").Replace(wikiPlain(title))
	return fmt.Sprintf("#region(%s)&bold(){%s}\n", heading, heading)
}

func exportWikiReviews(w io.Writer, paths []string, ledger wikiExportLedger) error {
	// Render every review before writing, so a bad checklist cannot leave a
	// partially exported month. Keep the input order for same-day streams.
	type stream struct {
		date time.Time
		body string
	}
	var streams []stream
	for _, path := range paths {
		base, ok := strings.CutSuffix(path, "-review.md")
		if !ok {
			return fmt.Errorf("%s: 複数指定できるのは -review.md のみです", path)
		}
		b, err := readWikiCatalog(base + ".json")
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := applyWikiChecklist(&b, string(data)); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		date := ledger.date(b.Entry)
		if len(paths) == 1 {
			return writeDatedWikiExport(w, b, "atwiki", "selected", date)
		}
		var body strings.Builder
		if err := writeDatedWikiExport(&body, b, "atwiki", "selected", date); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		day, _ := time.Parse("2006/01/02", date)
		streams = append(streams, stream{day, body.String()})
	}
	sort.SliceStable(streams, func(i, j int) bool {
		a, b := streams[i].date, streams[j].date
		return !a.IsZero() && (b.IsZero() || a.Before(b))
	})
	var buf strings.Builder
	buf.WriteString("**Season2のできごと\n")
	var month string
	for _, s := range streams {
		var next string
		if !s.date.IsZero() {
			next = s.date.Format("2006年1月")
		}
		if next != month {
			if month != "" {
				buf.WriteString("#endregion\n")
			}
			if next != "" {
				buf.WriteString(wikiRegion(next))
			}
			month = next
		}
		buf.WriteString(s.body)
	}
	if month != "" {
		buf.WriteString("#endregion\n")
	}
	_, err := io.WriteString(w, buf.String())
	return err
}

func readWikiCatalog(path string) (wikiCatalog, error) {
	var b wikiCatalog
	data, err := os.ReadFile(path)
	if err != nil {
		return b, err
	}
	err = json.Unmarshal(data, &b)
	return b, err
}

func writeWikiExport(w io.Writer, b wikiCatalog, format, pick string) error {
	return writeDatedWikiExport(w, b, format, pick, b.Entry.Date)
}

// A checklist must still match its companion JSON even after a ledger
// correction. Only the visible heading uses the updated date.
func writeDatedWikiExport(w io.Writer, b wikiCatalog, format, pick, date string) error {
	if b.Format != wikiFormat || !b.Complete {
		return errors.New("requires completed wiki-events output")
	}
	ids := slices.Clone(b.Selected)
	switch pick {
	case "":
		if format == "atwiki" {
			return errors.New("choose candidate IDs with -pick (use selected for a provisional draft)")
		}
		ids = nil
		for i := range b.Pool {
			ids = append(ids, i+1)
		}
	case "selected":
	default:
		ids = nil
		for _, s := range strings.Split(pick, ",") {
			id, err := strconv.Atoi(strings.TrimSpace(s))
			if err != nil {
				return fmt.Errorf("invalid ID %q", s)
			}
			ids = append(ids, id)
		}
	}
	if err := validateWikiIDs(ids, len(b.Pool)); err != nil {
		return err
	}
	for _, id := range ids {
		sources := append([]int{id}, b.Pool[id-1].Merged...)
		if err := validateWikiIDs(sources, len(b.Pool)); err != nil {
			return err
		}
		for _, sourceID := range sources {
			if len(b.Pool[sourceID-1].Evidence) == 0 {
				return fmt.Errorf("candidate %d has no evidence", sourceID)
			}
		}
	}
	start := func(id int) int64 {
		e := &b.Pool[id-1]
		if format == "atwiki" && e.reviewStart != nil {
			return *e.reviewStart
		}
		return e.Evidence[0].Start
	}
	sort.SliceStable(ids, func(i, j int) bool { return start(ids[i]) < start(ids[j]) })
	if date == "" || date == "yyyy/mm/dd" {
		date = "配信日要確認"
	}
	title := date + "　" + b.Entry.Title
	if b.Entry.Episode > 0 {
		title = fmt.Sprintf("%s　#%g　%s", date, b.Entry.Episode, b.Entry.Title)
	}
	var buf strings.Builder
	if format == "checklist" {
		return writeWikiChecklist(w, b, title, ids)
	}
	if format == "atwiki" {
		buf.WriteString(wikiRegion(title))
		for _, id := range ids {
			e := b.Pool[id-1]
			anchor := start(id)
			t, _, _ := strings.Cut(clockTime(anchor), ".")
			fmt.Fprintf(&buf, "-%s", wikiPlain(e.Text))
			if link := wikiPlayback(b.Entry, anchor); link != "" {
				fmt.Fprintf(&buf, "（[[%s>>%s]]）", t, link)
			}
			buf.WriteByte('\n')
		}
		buf.WriteString("#endregion\n")
	} else {
		fmt.Fprintf(&buf, "# %s\n\n", title)
		input, _, _, output, _, usd, priced := usageTotals(b.Model, b.Usage)
		fmt.Fprintf(&buf, "資料 %s ／ %s ／ 入力 %d・出力 %d トークン", b.Route, b.Model, input, output)
		if priced {
			fmt.Fprintf(&buf, " ／ 概算 $%.4f", usd)
		}
		fmt.Fprintf(&buf, "\n\n解析元　%s\n\n時刻は配信アーカイブ基準。☆は自動選定。発話と話者名は機械解析による確認用資料。\n", b.Source.Path)
		if len(b.Rejected) > 0 {
			buf.WriteString("\n### 抽出時に保留した候補\n\n以下の候補は推薦・Wiki出力に含めていません。回答の詳細はJSONの `rejected` に保存しています。\n\n")
			for _, r := range b.Rejected {
				fmt.Fprintf(&buf, "- 発話資料 %d〜%d の回答 %d　%s\n", r.FirstRow, r.LastRow, r.Number, r.Reason)
			}
		}
		for _, id := range ids {
			e := b.Pool[id-1]
			mark := ""
			if slices.Contains(b.Selected, id) {
				mark = " ☆"
			}
			fmt.Fprintf(&buf, "\n## %02d%s　%s\n\n", id, mark, e.Text)
			if e.Original != "" {
				fmt.Fprintf(&buf, "編集前　%s\n\n", e.Original)
			}
			if len(e.Merged) != 0 {
				fmt.Fprintf(&buf, "統合元　%s（以下に根拠発話を含む）\n\n", wikiIDList(e.Merged))
			}
			if e.Check != "" {
				fmt.Fprintf(&buf, "確認事項　%s\n\n", e.Check)
			}
			for _, q := range wikiReviewEvidence(b.Pool, e) {
				t, _, _ := strings.Cut(clockTime(q.Start), ".")
				if link := wikiPlayback(b.Entry, q.Start); link != "" {
					t = fmt.Sprintf("[%s](%s)", t, link)
				}
				fmt.Fprintf(&buf, "- %s　%s「%s」 （発話資料 %d）\n", t, q.Speaker, q.Text, q.ID)
			}
		}
	}
	_, err := io.WriteString(w, buf.String())
	return err
}
