package main

import (
	"slices"
	"strings"
	"unicode/utf8"
)

func sameCaptionVoice(a, b []string, names map[string]identity) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	if slices.Equal(a, b) {
		return !slices.ContainsFunc(a, func(id string) bool { return names[id].Mixed })
	}
	left, right := confirmedCaptionNames(a, names), confirmedCaptionNames(b, names)
	return len(left) == 1 && len(right) == 1 && left[0] == right[0]
}

func sentenceEnded(text string) bool {
	r, _ := utf8.DecodeLastRuneInString(strings.TrimSpace(text))
	return strings.ContainsRune("。！？!?.", r)
}

func briefReply(text string) bool {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "うん", "うんうん", "うんうんうん", "はい", "ええ", "そう", "そうです", "なるほど", "ありがとう", "yes", "no", "ok", "okay":
		return true
	}
	return false
}

// A brief overlap or dropout inside one speaker's utterance often splits a
// single word into several cues. Require the same solo voice on both sides.
func bridgeCaptionGap(left, mid, right cue, names map[string]identity) bool {
	if slices.ContainsFunc(mid.Speakers, func(id string) bool { return names[id].Mixed }) {
		return false
	}
	if len(left.Speakers) != 1 || len(right.Speakers) != 1 || len(mid.Speakers) == 1 ||
		!sameCaptionVoice(left.Speakers, right.Speakers, names) ||
		mid.Start-left.End > 650 || right.Start-mid.End > 650 ||
		mid.End-mid.Start > 700 || utf8.RuneCountInString(mid.Text) > 6 ||
		briefReply(mid.Text) || briefReply(left.Text) || briefReply(right.Text) || sentenceEnded(mid.Text) || sentenceEnded(left.Text) {
		return false
	}
	if len(mid.Speakers) == 0 {
		return mid.End-mid.Start <= 400
	}
	for _, id := range mid.Speakers {
		if sameCaptionVoice(left.Speakers, []string{id}, names) {
			return true
		}
	}
	return false
}

func editSpeechCues(t transcript, names map[string]identity) []cue {
	return joinCaptionCues(cues(t), t.Source.Language, names, nil)
}

// decisions[i] controls the boundary immediately before parts[i].
func joinCaptionCues(parts []cue, lang string, names map[string]identity, decisions map[int]string) []cue {
	for i := 1; i+1 < len(parts); i++ {
		if bridgeCaptionGap(parts[i-1], parts[i], parts[i+1], names) {
			parts[i].Speakers = parts[i-1].Speakers
		}
	}
	var joined []cue
	for i, c := range parts {
		if len(joined) > 0 {
			prev := &joined[len(joined)-1]
			gap := c.Start - prev.End
			prevLen, curLen := utf8.RuneCountInString(prev.Text), utf8.RuneCountInString(c.Text)
			short := min(prevLen, curLen) <= 6 && !briefReply(prev.Text) && !briefReply(c.Text)
			// A lone syllable following a pause can be the start of the next word.
			if gap > 1000 && prevLen > 6 && curLen <= 2 && i+1 < len(parts) &&
				parts[i+1].Start-c.End <= 2300 && sameCaptionVoice(c.Speakers, parts[i+1].Speakers, names) {
				short = false
			}
			join := gap <= 1000 || (gap <= 2300 && short)
			switch decisions[i] {
			case "separate":
				join = false
			case "join":
				join = gap >= 0 && gap <= 2300 && len(prev.Speakers) == 1 && len(c.Speakers) == 1
			}
			if sameCaptionVoice(prev.Speakers, c.Speakers, names) && !sentenceEnded(prev.Text) &&
				join && c.End-prev.Start <= 8000 &&
				prevLen+curLen <= 44 {
				prev.Text = joinText(prev.Text, c.Text, lang)
				prev.End = max(prev.End, c.End)
				continue
			}
		}
		joined = append(joined, c)
	}
	return joined
}
