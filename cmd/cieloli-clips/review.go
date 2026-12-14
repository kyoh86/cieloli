package main

import (
	"fmt"
	"io"
	"net/url"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

func clockTime(ms int64) string {
	return fmt.Sprintf("%02d:%02d:%02d.%03d", ms/3600000, ms/60000%60, ms/1000%60, ms%1000)
}

func speakerName(id string, names map[string]identity) string {
	n := names[id]
	if n.Mixed {
		return id + "（ID内で人物が混在）"
	}
	if n.Group != "" {
		label := "同一話者候補 " + n.Group + "（" + id + "）"
		if n.Suggested {
			label += "・名前候補 " + n.Name
		}
		return label
	}
	if n.Name == "" {
		return id
	}
	if n.Suggested {
		return n.Name + "（候補・" + id + "）"
	}
	return n.Name + "（" + id + "）"
}

func who(ids []string, names map[string]identity) string {
	if len(ids) == 0 {
		return "話者不明"
	}
	list := make([]string, len(ids))
	for i, id := range ids {
		list[i] = speakerName(id, names)
	}
	if len(ids) > 1 {
		return strings.Join(list, "＋") + "［同時発話］"
	}
	return list[0]
}

func printSpeakers(t transcript, names map[string]identity) {
	for _, s := range t.Speakers {
		n := names[s.ID]
		name := n.Name
		if n.Mixed {
			name = "ID内で人物が混在"
		} else if name == "" {
			name = "未確定"
		} else if n.Suggested {
			name += "（候補）"
		}
		fmt.Printf("%s\t%s\t%s\n", s.ID, clockTime(s.Sample), name)
	}
}

func joinText(a, b, lang string) string {
	b = strings.TrimSpace(b)
	if a == "" || b == "" {
		return a + b
	}
	last, _ := utf8.DecodeLastRuneInString(a)
	first, _ := utf8.DecodeRuneInString(b)
	if !unicode.IsPunct(first) && (lang != "ja" && lang != "zh" || (last < 128 && first < 128 && !unicode.IsSpace(last))) {
		return a + " " + b
	}
	return a + b
}

type cue struct {
	span
	Text string
}

func cues(t transcript) []cue {
	var result []cue
	for _, w := range t.Words {
		if n := len(result); n > 0 {
			last := &result[n-1]
			if slices.Equal(last.Speakers, w.Speakers) && w.Start-last.End <= 1000 && w.End-last.Start <= 8000 {
				last.End = max(last.End, w.End)
				last.Text = joinText(last.Text, w.Text, t.Source.Language)
				continue
			}
		}
		result = append(result, cue{w.span, strings.TrimSpace(w.Text)})
	}
	return result
}

func contains(s, query string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(query))
}

func writeTranscript(w io.Writer, t transcript, names map[string]identity, query, format string) error {
	return writeTranscriptCues(w, cues(t), names, query, format)
}

func writeTranscriptCues(w io.Writer, captions []cue, names map[string]identity, query, format string) error {
	n := 0
	for _, c := range captions {
		line := who(c.Speakers, names) + "　" + c.Text
		if !contains(line, query) {
			continue
		}
		n++
		from, to := clockTime(c.Start), clockTime(max(c.Start+1, c.End))
		var err error
		if format == "srt" {
			_, err = fmt.Fprintf(w, "%d\n%s --> %s\n%s\n\n", n, strings.ReplaceAll(from, ".", ","), strings.ReplaceAll(to, ".", ","), line)
		} else {
			_, err = fmt.Fprintf(w, "%s  %s\n", from, line)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

type candidate struct {
	first, last int
	score       int
	reason      string
}

func candidates(cs []cue, names map[string]identity, query string) []candidate {
	var ranked []candidate
	for i := range cs {
		seen := map[string]bool{}
		changes := 0
		found := query == ""
		j := i
		for ; j < len(cs) && cs[j].End-cs[i].Start <= 45000; j++ {
			c := cs[j]
			if j > i && c.Start-cs[j-1].End > 5000 {
				break
			}
			for _, id := range c.Speakers {
				seen[id] = true
			}
			if j > i && len(c.Speakers) > 0 && len(cs[j-1].Speakers) > 0 && !slices.Equal(c.Speakers, cs[j-1].Speakers) {
				changes++
			}
			if !found {
				found = contains(who(c.Speakers, names)+" "+c.Text, query)
			}
		}
		if j == i || !found || (query == "" && len(seen) < 2) {
			continue
		}
		ranked = append(ranked, candidate{i, j - 1, changes, fmt.Sprintf("話者の切り替わり %d 回", changes)})
	}
	return ranked
}

func topCandidates(cs []cue, ranked []candidate, limit int) []candidate {
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].score > ranked[j].score })
	var result []candidate
	for _, x := range ranked {
		overlap := slices.ContainsFunc(result, func(y candidate) bool {
			return cs[x.first].Start < cs[y.last].End && cs[y.first].Start < cs[x.last].End
		})
		if !overlap {
			result = append(result, x)
		}
		if len(result) == limit {
			break
		}
	}
	return result
}

func printClips(cs []cue, names map[string]identity, id string, results []candidate) {
	if len(results) == 0 {
		fmt.Println("条件に合う候補はありません。")
		return
	}
	for _, x := range results {
		first, last := cs[x.first], cs[x.last]
		fmt.Printf("%s – %s　%s", clockTime(first.Start), clockTime(last.End), x.reason)
		if id != "" {
			q := url.Values{"v": {id}, "t": {fmt.Sprintf("%ds", first.Start/1000)}}
			fmt.Printf("　https://www.youtube.com/watch?%s", q.Encode())
		}
		fmt.Println()
		for _, c := range cs[x.first : x.last+1] {
			fmt.Printf("  %s  %s　%s\n", clockTime(c.Start), who(c.Speakers, names), c.Text)
		}
	}
}
