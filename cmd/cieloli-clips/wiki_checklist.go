package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Candidate numbers are local to one extraction. Re-extracting even the same
// video can change their meaning, so bind the list to the original evidence.
func wikiChecklistStamp(b wikiCatalog) (string, error) {
	data, err := json.Marshal([]any{b.Entry, b.Pool})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("<!-- cieloli-review %x -->", sha256.Sum256(data)), nil
}

func wikiChecklistTime(e wikiEvent) string {
	t, _, _ := strings.Cut(clockTime(e.Evidence[0].Start), ".")
	return t
}

func writeWikiChecklist(w io.Writer, b wikiCatalog, title string, ids []int) error {
	stamp, err := wikiChecklistStamp(b)
	if err != nil {
		return err
	}
	var buf, notes, merges, links strings.Builder
	fmt.Fprintf(&buf, "# %s\n\n", title)
	buf.WriteString("掲載する行にチェック。本文と再生時刻は同じ行で編集できます。IDは残してください。☆ は自動推薦、※ は要確認。")
	if archiveKey.MatchString(b.Entry.Key) {
		path := wikiArchiveBase(b.Entry.Key) + "-all.md"
		fmt.Fprintf(&buf, "根拠発話は [%s](%s) にあります", path, path)
	}
	buf.WriteString("\n\n")
	// Keep tasks contiguous for range toggles and URLs out of the way in
	// plain-text editors. Each ID doubles as the Markdown link reference.
	oneLine := strings.NewReplacer("\r", " ", "\n", " ")
	for _, id := range ids {
		e := b.Pool[id-1]
		marks := ""
		if slices.Contains(b.Selected, id) {
			marks += " ☆"
		}
		if e.Check != "" {
			marks += " ※"
			fmt.Fprintf(&notes, "- %02d　%s\n", id, oneLine.Replace(e.Check))
		}
		if len(e.Merged) > 0 {
			fmt.Fprintf(&merges, "- ID%02d に %s を統合\n", id, wikiIDList(e.Merged))
		}
		text := oneLine.Replace(strings.TrimSpace(e.Text))
		fmt.Fprintf(&buf, "- [ ] [%s%s][ID%02d] %s\n", wikiChecklistTime(e), marks, id, text)
		if url := wikiPlayback(b.Entry, e.Evidence[0].Start); url != "" {
			fmt.Fprintf(&links, "[ID%02d]: %s\n", id, url)
		}
	}
	if merges.Len() > 0 {
		fmt.Fprintf(&buf, "\n## 統合した候補\n\nまとめて載せる場合は左側の行だけにチェックします。元の候補も個別に選べます\n\n%s", merges.String())
	}
	if notes.Len() > 0 {
		fmt.Fprintf(&buf, "\n## 確認事項\n\n%s", notes.String())
	}
	fmt.Fprintf(&buf, "\n%s\n%s\n", links.String(), stamp)
	_, err = io.WriteString(w, buf.String())
	return err
}

var wikiTask = regexp.MustCompile(`^[-+*]\s+\[([ xX])\]\s+\[([0-9]+:[0-9]{2}:[0-9]{2})(?: [☆※])*\]\[ID([0-9]+)\]\s+(.+)$`)

// The visible time can move the playback link to the start of the scene.
// The recording identity and evidence still come from the stamped JSON.
func applyWikiChecklist(b *wikiCatalog, text string) error {
	stamp, err := wikiChecklistStamp(*b)
	if err != nil {
		return err
	}
	if !strings.Contains(text, stamp) {
		return errors.New("チェックリストと元の JSON が一致しません。末尾の識別行とファイルの組み合わせを確認してください")
	}
	pool := slices.Clone(b.Pool)
	seen := make(map[int]bool)
	var picked []int
	inList := false
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		m := wikiTask.FindStringSubmatch(line)
		if m == nil {
			if (inList && line != "") || strings.HasPrefix(line, "- [") {
				return fmt.Errorf("%d行目の形式を確認してください。候補は1行ずつ、時刻と ID を残してください", i+1)
			}
			inList = false
			continue
		}
		inList = true
		id, err := strconv.Atoi(m[3])
		if err != nil || id < 1 || id > len(b.Pool) || seen[id] {
			return fmt.Errorf("%d行目の ID%s が重複しているか範囲外です", i+1, m[3])
		}
		seen[id] = true
		e := &pool[id-1]
		if len(e.Evidence) == 0 {
			return fmt.Errorf("%d行目の ID%s に根拠発話がありません", i+1, m[3])
		}
		var h, min, sec uint32
		if _, err := fmt.Sscanf(m[2], "%d:%d:%d", &h, &min, &sec); err != nil || min >= 60 || sec >= 60 {
			return fmt.Errorf("%d行目の ID%s の再生時刻 %q を確認してください。分と秒は00〜59です", i+1, m[3], m[2])
		}
		if m[1] != " " {
			header, _, _ := strings.Cut(line, "][ID")
			e.reviewStar = strings.Contains(header, "☆")
			start := (int64(h)*3600 + int64(min)*60 + int64(sec)) * 1000
			// Preserve sub-second ordering when the displayed time was not edited.
			if start/1000 != e.Evidence[0].Start/1000 {
				e.reviewStart = &start
			}
			e.Text = strings.TrimSpace(m[4])
			picked = append(picked, id)
		}
	}
	for i := range b.Pool {
		if !seen[i+1] {
			return fmt.Errorf("ID%02d がありません。掲載しない行は削除せずチェックを外してください", i+1)
		}
	}
	if len(picked) == 0 {
		return errors.New("掲載する候補にチェックがありません")
	}
	b.Pool = pool
	b.Selected = picked
	return nil
}
