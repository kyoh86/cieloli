package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

const (
	wikiNamesFile   = "wiki-names.tsv"
	wikiRosterURL   = "https://w.atwiki.jp/streamergta5/pages/19.html"
	wikiNamesHeader = "キャラクター名\tふりがな\tS2参加\t組織名(S2)\t別名\t手がかり"
)

// Only Clues is maintained locally. It may contain mishearings, so never use
// it as a spelling or an assertion about the character.
type wikiName struct {
	Name, Reading, S2, Groups, Aliases, Clues string
}

func (p wikiName) row() string {
	return strings.Join([]string{p.Name, p.Reading, p.S2, p.Groups, p.Aliases, p.Clues}, "\t")
}

func readWikiNames(path string) ([]wikiName, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	var names []wikiName
	seen := make(map[string]bool)
	header := false
	for line := 1; s.Scan(); line++ {
		text := strings.TrimPrefix(s.Text(), "\uFEFF")
		if text == "" || strings.HasPrefix(text, "# ") {
			continue
		}
		if !header && text == wikiNamesHeader {
			header = true
			continue
		}
		c := strings.Split(text, "\t")
		if !header || len(c) != 6 || c[0] == "" || (c[2] != "〇" && c[2] != "-") || !utf8.ValidString(text) {
			return nil, fmt.Errorf("%s の%d行目が不正です。タブ区切りの6列を確認してください", path, line)
		}
		if seen[c[0]] {
			return nil, fmt.Errorf("%s の%d行目の名前が重複しています %q", path, line, c[0])
		}
		seen[c[0]] = true
		names = append(names, wikiName{c[0], c[1], c[2], c[3], c[4], c[5]})
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("%s にキャラクターがありません", path)
	}
	return names, nil
}

func loadWikiNameIndex(data, path string) (*wikiNameIndex, error) {
	optional := path == ""
	if optional {
		path = filepath.Join(data, wikiNamesFile)
	}
	names, err := readWikiNames(path)
	if optional && errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return indexWikiNames(names), nil
}

func wikiNamesCommand(f *flag.FlagSet, args []string, w io.Writer) error {
	path := f.String("names", filepath.Join(".cieloli", wikiNamesFile), "local character dictionary")
	from := f.String("import", "", "import the participant table from saved HTML")
	if err := f.Parse(args); err != nil {
		return err
	}
	if *from != "" {
		if f.NArg() != 0 {
			return errors.New("usage: wiki-names -import participants.html")
		}
		if err := importWikiNames(*from, *path); err != nil {
			return err
		}
	}
	names, err := readWikiNames(*path)
	if err != nil {
		return err
	}
	if f.NArg() == 0 {
		s2 := 0
		for _, p := range names {
			if p.S2 == "〇" {
				s2++
			}
		}
		_, err = fmt.Fprintf(w, "%s　%d人（S2参加印あり %d人）\n", *path, len(names), s2)
		return err
	}
	if _, err := fmt.Fprintln(w, wikiNamesHeader); err != nil {
		return err
	}
	queries := slices.Clone(f.Args())
	for i, q := range queries {
		queries[i] = wikiNameKey(q)
	}
	for _, p := range names {
		for _, q := range queries {
			if p.matches(q) {
				if _, err := fmt.Fprintln(w, p.row()); err != nil {
					return err
				}
				break
			}
		}
	}
	return nil
}

func (p wikiName) matches(q string) bool {
	if q == "" {
		return false
	}
	if q == "jts" && strings.Contains(p.Groups, "ジョアンナテクノサービス") {
		return true
	}
	for _, v := range []string{p.Name, p.Reading, p.Groups, p.Aliases, p.Clues} {
		if v != "-" && strings.Contains(wikiNameKey(v), q) {
			return true
		}
	}
	return false
}

func wikiNameKey(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r) || r == '・':
			return -1
		case 'ァ' <= r && r <= 'ヶ':
			return r - ('ァ' - 'ぁ')
		}
		return unicode.ToLower(r)
	}, norm.NFKC.String(s))
}

// A trie lets us look up names inside continuous Japanese text without
// scanning every utterance once per name. Shared keys carry no suggestion.
type wikiNameIndex struct {
	next      map[rune]*wikiNameIndex
	person    *wikiName
	ambiguous bool
}

func (idx *wikiNameIndex) add(key string, p *wikiName) {
	if key == "" || key == "-" {
		return
	}
	for _, r := range key {
		if idx.next == nil {
			idx.next = make(map[rune]*wikiNameIndex)
		}
		if idx.next[r] == nil {
			idx.next[r] = new(wikiNameIndex)
		}
		idx = idx.next[r]
	}
	if idx.person != nil && idx.person != p {
		idx.ambiguous = true
	}
	idx.person = p
}

func indexWikiNames(names []wikiName) *wikiNameIndex {
	idx := new(wikiNameIndex)
	for i := range names {
		p := &names[i]
		// Both prompts already identify the point-of-view character.
		if p.S2 != "〇" || wikiNameKey(p.Name) == "えぐちきの子" {
			continue
		}
		for _, s := range []string{p.Name, p.Reading} {
			full := wikiNameKey(s)
			// Ordinary words and phrases such as ハンバーガー and 〜たらちゃんと
			// otherwise match a full character name in everyday conversation.
			n := utf8.RuneCountInString(full)
			if full != "はんばーがー" && (n >= 6 || n >= 3 && hasHan(full)) {
				idx.add(full, p)
			}
			idx.addCalls(full, p)
			for _, part := range strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '・' }) {
				idx.addCalls(wikiNameKey(part), p)
			}
		}
		for alias := range strings.SplitSeq(p.Aliases, "|") {
			idx.addCalls(wikiNameKey(alias), p)
		}
		for s := range strings.SplitSeq(p.Clues, "|") {
			idx.add(wikiNameKey(s), p)
		}
	}
	return idx
}

func hasHan(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.Han, r) })
}

func (idx *wikiNameIndex) addCalls(key string, p *wikiName) {
	// Two kana before ちゃん, さん etc. often come from the preceding
	// sentence. Require an explicit clue for short calls like ギル君.
	n := utf8.RuneCountInString(key)
	if n < 2 || (n == 2 && !hasHan(key)) || slices.Contains([]string{"みんな", "ちゃん", "みなさま"}, key) {
		return
	}
	for _, suffix := range []string{"さん", "ちゃん", "くん", "君", "様", "先輩", "社長"} {
		idx.add(key+suffix, p)
	}
}

// Match utterances independently. Speaker labels, summaries, earlier reviews
// and neighboring episodes must not introduce roster candidates.
func (idx *wikiNameIndex) batchHints(lines []wikiLine) string {
	if idx == nil {
		return ""
	}
	texts := make([]string, len(lines))
	for i, l := range lines {
		texts[i] = l.Quote.Text
	}
	return idx.hints(texts)
}

func (idx *wikiNameIndex) selectionHints(pool []wikiEvent) string {
	var texts []string
	for _, e := range pool {
		for _, q := range e.Evidence {
			texts = append(texts, q.Text)
		}
	}
	return idx.hints(texts)
}

const wikiNameLimit = 12

func (idx *wikiNameIndex) hints(texts []string) string {
	if idx == nil {
		return ""
	}
	counts := map[*wikiName]int{}
	var hits []*wikiName
	for _, text := range texts {
		runes := []rune(wikiNameKey(text))
		for i := 0; i < len(runes); {
			node := idx
			var hit *wikiName
			end := i + 1
			for j := i; j < len(runes); j++ {
				node = node.next[runes[j]]
				if node == nil {
					break
				}
				if node.person != nil {
					end, hit = j+1, node.person
					if node.ambiguous {
						hit = nil
					}
				}
			}
			if hit != nil {
				if counts[hit] == 0 {
					hits = append(hits, hit)
				}
				counts[hit]++
			}
			i = end
		}
	}
	if len(hits) == 0 {
		return ""
	}
	slices.SortStableFunc(hits, func(a, b *wikiName) int { return counts[b] - counts[a] })
	var data strings.Builder
	data.WriteString("表記候補（名簿の名前と読み。発話や登場の根拠にしない）\n")
	for _, p := range hits[:min(len(hits), wikiNameLimit)] {
		fmt.Fprintf(&data, "%q %q\n", wikiExcerpt(p.Name, 36), wikiExcerpt(p.Reading, 36))
	}
	return data.String()
}
