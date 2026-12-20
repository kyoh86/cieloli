package main

import (
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/net/html"
)

// Seed a new dictionary with calls and likely ASR variants from this series.
// Subsequent imports preserve local edits, including removal of a clue.
//
//go:embed wiki_name_clues.tsv
var wikiNameClues string

// Read the table locally. Ignore player names, accounts and all other tables.
func rosterCell(n *html.Node) string {
	var b strings.Builder
	for child := range n.Descendants() {
		switch {
		case child.Type == html.TextNode:
			b.WriteString(strings.ReplaceAll(child.Data, "\n", " "))
		case child.Type == html.ElementNode && child.Data == "br":
			b.WriteByte('\n')
		}
	}
	var lines []string
	for s := range strings.SplitSeq(b.String(), "\n") {
		if fields := strings.Fields(s); len(fields) > 0 {
			lines = append(lines, strings.Join(fields, " "))
		}
	}
	return strings.Join(lines, "\n")
}

var rosterAnnotation = regexp.MustCompile("[（(]([^）)]+)[）)]")
var rosterFormerName = regexp.MustCompile("^旧(?:姓)?[：: ]*")

func rosterName(name, reading, season, groups string) (wikiName, error) {
	switch season {
	case "○", "〇", "◯":
		season = "〇"
	case "-", "":
		season = "-"
	default:
		return wikiName{}, fmt.Errorf("%s のS2参加欄を認識できません %q", name, season)
	}
	first, rest, _ := strings.Cut(name, "\n")
	var aliases []string
	addAlias := func(s string) {
		s = strings.TrimSpace(rosterFormerName.ReplaceAllString(s, ""))
		s = strings.TrimSuffix(s, ",他")
		if strings.ContainsFunc(s, unicode.IsLetter) && !strings.Contains(s, "/") && !slices.Contains(aliases, s) {
			aliases = append(aliases, s)
		}
	}
	for _, m := range rosterAnnotation.FindAllStringSubmatch(name, -1) {
		addAlias(m[1])
	}
	for other := range strings.SplitSeq(rosterAnnotation.ReplaceAllString(rest, ""), "\n") {
		addAlias(other)
	}
	first = strings.TrimSpace(rosterAnnotation.ReplaceAllString(first, ""))
	reading, _, _ = strings.Cut(reading, "\n")
	reading = strings.ReplaceAll(rosterAnnotation.ReplaceAllString(reading, ""), "う゛", "ゔ")
	if first == "" {
		return wikiName{}, errors.New("参加者の名前が空です")
	}
	return wikiName{first, reading, season, strings.ReplaceAll(groups, "\n", "|"), strings.Join(aliases, "|"), "-"}, nil
}

func parseWikiRoster(r io.Reader) ([]wikiName, error) {
	doc, err := html.Parse(r)
	if err != nil {
		return nil, err
	}
	for table := range doc.Descendants() {
		if table.Type != html.ElementNode || table.Data != "table" {
			continue
		}
		var names []wikiName
		seen := make(map[string]bool)
		var header []string
		var name, reading, season, groups int
		for tr := range table.Descendants() {
			if tr.Type != html.ElementNode || tr.Data != "tr" {
				continue
			}
			var cells []string
			for td := range tr.ChildNodes() {
				if td.Type == html.ElementNode && (td.Data == "td" || td.Data == "th") {
					cells = append(cells, rosterCell(td))
				}
			}
			if len(cells) == 0 {
				continue
			}
			if slices.Contains(cells, "キャラクター名") {
				header = cells
				name = slices.Index(header, "キャラクター名")
				reading = slices.Index(header, "ふりがな")
				season = slices.Index(header, "S2参加")
				groups = slices.Index(header, "組織名(S2)")
				if min(reading, season, groups) < 0 {
					header = nil
				}
				continue
			}
			if header == nil {
				continue
			}
			if len(cells) != len(header) {
				return nil, fmt.Errorf("参加者一覧の%d人目で列数が一致しません", len(names)+1)
			}
			p, err := rosterName(cells[name], cells[reading], cells[season], cells[groups])
			if err != nil {
				return nil, err
			}
			if seen[p.Name] {
				return nil, fmt.Errorf("参加者の名前が重複しています %q", p.Name)
			}
			seen[p.Name] = true
			names = append(names, p)
		}
		if len(names) > 0 {
			return names, nil
		}
	}
	return nil, errors.New("参加者一覧の表が見つかりません。閲覧できているページをHTMLで保存してください")
}

func importWikiNames(src, dest string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	names, err := parseWikiRoster(f)
	if err != nil {
		return err
	}
	lock, err := lockOutput(dest)
	if err != nil {
		return err
	}
	defer lock.Close()
	old, err := readWikiNames(dest)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(old) > len(names) {
		return fmt.Errorf("名簿が%d人から%d人に減るため、別の -names に保存して確認してください", len(old), len(names))
	}
	defaults := map[string]string{}
	for line := range strings.Lines(wikiNameClues) {
		name, clues, _ := strings.Cut(strings.TrimSpace(line), "\t")
		defaults[name] = clues
	}
	clues := map[string]string{}
	for _, p := range old {
		delete(defaults, p.Name)
		if p.Clues != "" && p.Clues != "-" {
			clues[p.Name] = p.Clues
		}
	}
	for i, p := range names {
		if v, ok := clues[p.Name]; ok {
			names[i].Clues = v
			delete(clues, p.Name)
		} else if v, ok := defaults[p.Name]; ok {
			names[i].Clues = v
		}
	}
	if len(clues) > 0 {
		return errors.New("手がかりを引き継げない名前があります。別の -names に保存して確認してください")
	}
	return atomicDocument(dest, func(w io.Writer) error {
		if _, err := fmt.Fprintf(w, "# ストグラ まとめ @ウィキ 参加者一覧 %s\n%s\n", wikiRosterURL, wikiNamesHeader); err != nil {
			return err
		}
		for _, p := range names {
			if _, err := fmt.Fprintln(w, p.row()); err != nil {
				return err
			}
		}
		return nil
	})
}
