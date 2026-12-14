package main

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// CrispASR can decode a character in the segment text but omit its UTF-8
// byte pieces from the timed words. Use those words as anchors in the text.
func restoreASRText(text string, words []word) error {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	if len(words) == 0 {
		return fmt.Errorf("%w: non-empty segment has no words", errWordTiming)
	}
	for i := range words {
		before, after, ok := strings.Cut(text, strings.TrimSpace(words[i].Text))
		if !ok {
			return fmt.Errorf("%w: word %q missing from segment text", errWordTiming, words[i].Text)
		}
		text = after
		// Keep an omitted part of a kanji compound with its timed stem
		// (心 + 臓). A separator ends the compound, even across speakers.
		if i > 0 {
			last, _ := utf8.DecodeLastRuneInString(words[i-1].Text)
			if unicode.Is(unicode.Han, last) {
				suffix := strings.TrimLeftFunc(before, func(r rune) bool { return unicode.Is(unicode.Han, r) })
				words[i-1].Text += before[:len(before)-len(suffix)]
				before = suffix
			}
		}
		words[i].Text = asrMissingText(before) + words[i].Text
	}
	words[len(words)-1].Text += asrMissingText(text)
	return nil
}

// The aligner also omits standalone punctuation and whitespace by design.
// Keep the existing caption style while restoring missing spoken content.
func asrMissingText(gap string) string {
	if !strings.ContainsFunc(gap, func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r)
	}) {
		return ""
	}
	return strings.TrimFunc(gap, unicode.IsPunct)
}
