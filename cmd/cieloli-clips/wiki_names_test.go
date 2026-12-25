package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWikiNamesImportAndSearch(t *testing.T) {
	const page = `<table><tr><td>メニュー</td></tr></table>
	<table><thead><tr><th>キャラクター名</th><th>ふりがな</th><th>組織名(S1)</th>
	<th>組織名(S2)</th><th>プレイヤー名</th><th>S2参加</th></tr></thead><tbody>
	<tr><td><a>佐藤　緑</a><br>旧姓：青田　緑<br>（ミドリン）</td>
	<td>さとう　みどり</td><td>旧組織</td><td><a>ジョアンナテクノサービス</a><br>Another Shop</td><td>配信者</td><td>○</td></tr>
	<tr><td>青木　健(2023/11/29~)</td><td>あおき けん</td><td>-</td><td>-</td><td>配信者</td><td>-</td></tr>
	</tbody></table>`
	dir := t.TempDir()
	path, src := filepath.Join(dir, wikiNamesFile), filepath.Join(dir, "participants.html")
	write := func(file, text string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) string {
		t.Helper()
		var out strings.Builder
		if err := wikiNamesCommand(flag.NewFlagSet("wiki-names", flag.ContinueOnError), append([]string{"-names", path}, args...), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if idx, err := loadWikiNameIndex(dir, ""); err != nil || idx.hints(nil) != "" {
		t.Fatal(idx, err)
	}
	if _, err := loadWikiNameIndex(dir, path); err == nil {
		t.Fatal("explicit missing file accepted")
	}
	write(src, page)
	if s := run("-import", src); !strings.Contains(s, "2人（S2参加印あり 1人）") {
		t.Fatal(s)
	}
	for _, q := range []string{"佐藤緑", "ﾐﾄﾞﾘ", "青田", "ミドリン", "JTS", "another shop"} {
		got := run(q)
		if !strings.Contains(got, "佐藤 緑\tさとう みどり\t〇\tジョアンナテクノサービス|Another Shop") || strings.Contains(got, "青木") || strings.Contains(got, "配信者") || strings.Contains(got, "旧組織") {
			t.Fatalf("%s: %s", q, got)
		}
	}
	if got := run("あおき"); !strings.Contains(got, "青木 健\tあおき けん\t-") {
		t.Fatal(got)
	}
	read := func() string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	write(path, strings.Replace(read(), "\t-\n", "\tみどちゃん|ミドさん\n", 1))
	write(src, strings.ReplaceAll(page, "Another Shop", "New shop"))
	run("-import", src)
	before := read()
	if !strings.Contains(before, "New shop") || !strings.Contains(run("みどちゃん"), "佐藤 緑") {
		t.Fatal(before)
	}
	idx, err := loadWikiNameIndex(dir, "")
	if err != nil || !strings.Contains(idx.hints([]string{"みどちゃん"}), "佐藤 緑") {
		t.Fatal(err)
	}
	for _, bad := range []string{"<h1>ログイン</h1>", strings.ReplaceAll(page, "佐藤", "新姓"), strings.ReplaceAll(page, "○", "?"), strings.ReplaceAll(page, "青木　健", "佐藤　緑")} {
		write(src, bad)
		if importWikiNames(src, path) == nil || read() != before {
			t.Fatal("failed refresh changed dictionary")
		}
	}
}

func TestWikiNameHints(t *testing.T) {
	idx := indexWikiNames([]wikiName{
		{Name: "テクス・ギルベルト", Reading: "てくす ぎるべると", S2: "〇", Clues: "ギル君|ギルくん"},
		{Name: "小峯 玲", Reading: "こみね れい", S2: "〇", Clues: "小峰さん", Aliases: "ハイライト"},
		{Name: "佐藤 さくら", S2: "〇", Clues: "さくちゃん"},
		{Name: "田中 さくら", S2: "〇", Clues: "さくちゃん"},
		{Name: "ハン バーガー", S2: "〇"},
		{Name: "タラ ちゃん", S2: "〇"},
		{Name: "えぐち きの子", S2: "〇", Clues: "ねずみさん"},
		{Name: "先代 社長", S2: "-", Clues: "前の社長"},
	})
	for _, s := range []string{"ギル君", "ｷﾞﾙｸﾝ", "テクス　ギルベルト", "てくすぎるべると"} {
		if !strings.Contains(idx.hints([]string{s}), "テクス・ギルベルト") {
			t.Fatal(s)
		}
	}
	for _, s := range []string{"小峯さん", "小峰さん", "ｺﾐﾈさん", "ハイライトさん"} {
		if !strings.Contains(idx.hints([]string{s}), "小峯 玲") {
			t.Fatal(s)
		}
	}
	if got := idx.hints([]string{"ハンバーガーを買って帰ったらちゃんと食べてね", "さくらさん", "さくちゃん", "みんな", "ねずみさん", "前の社長", "ギル", "君"}); got != "" {
		t.Fatal(got)
	}
	q := topicQuote{Speaker: "小峰さん", Text: "こんにちは"}
	if got := idx.hints(wikiUtterances([]wikiLine{{Hint: "ギル君", Quote: q}})); got != "" {
		t.Fatal(got)
	}
	if got := idx.selectionHints([]wikiEvent{{Text: "ギル君", Check: "小峰さん", Evidence: []wikiEvidence{{topicQuote: q}}}}); got != "" {
		t.Fatal(got)
	}
}

func TestWikiNameHintBudget(t *testing.T) {
	var names []wikiName
	var words []string
	for i := 0; i < wikiNameLimit+1; i++ {
		name := fmt.Sprintf("登場人物%02d", i)
		names = append(names, wikiName{Name: name, S2: "〇"})
		words = append(words, name)
	}
	got := indexWikiNames(names).hints(append(words, words[wikiNameLimit]))
	if strings.Count(got, "登場人物") != wikiNameLimit || !strings.Contains(got, words[wikiNameLimit]) || strings.Contains(got, words[wikiNameLimit-1]) {
		t.Fatal(got)
	}
}
