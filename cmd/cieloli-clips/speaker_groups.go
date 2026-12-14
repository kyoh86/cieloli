package main

import (
	"cmp"
	"slices"
)

const reviewGroupSimilarity = 0.80
const automaticGroupSimilarity = 0.84
const minGroupSampleMS = 3000

// Only count material soloVoiceAudio can use for the stored embedding. A profile
// describes its first block even when the ID was subsequently used for hours.
func usableVoiceMS(duration int64) int64 {
	if duration < 500 {
		return 0
	}
	return min(duration, 8000)
}

// Find unresolved IDs that can be compared together. Every pair in a group
// must pass the threshold and occur in disjoint diarization blocks.
func speakerGroups(t transcript, voices voiceResolution, threshold float64) [][]string {
	type profile struct {
		blocks  map[int64]bool
		cleanMS int64
		name    string
	}
	profiles := make([]profile, len(t.Speakers))
	index := make(map[string]int)
	for i, s := range t.Speakers {
		n := voices.identity(s.ID)
		if len(s.Vector) == 0 || n.Mixed || (n.Name != "" && !n.Suggested) {
			continue
		}
		profiles[i] = profile{blocks: make(map[int64]bool), name: n.Name}
		index[s.ID] = i
	}
	markBlocks := func(turn span) {
		if turn.End <= turn.Start {
			return
		}
		first, last := (turn.Start-t.Source.Start)/blockMS, (turn.End-1-t.Source.Start)/blockMS
		for _, id := range turn.Speakers {
			i, ok := index[id]
			if !ok {
				continue
			}
			for b := first; b <= last; b++ {
				profiles[i].blocks[b] = true
			}
			if len(turn.Speakers) == 1 {
				start := t.Source.Start + (t.Speakers[i].Sample-t.Source.Start)/blockMS*blockMS
				profiles[i].cleanMS += usableVoiceMS(min(turn.End, start+blockMS) - max(turn.Start, start))
			}
		}
	}
	for _, turn := range t.Turns {
		markBlocks(turn)
	}
	for _, w := range t.Words {
		if len(w.Speakers) > 1 {
			markBlocks(w.span)
		}
	}
	var edges []voicePair
	compatible := make([]map[int]bool, len(profiles))
	for i, a := range profiles {
		if a.cleanMS < minGroupSampleMS {
			continue
		}
		compatible[i] = make(map[int]bool)
		for j, b := range profiles[:i] {
			if b.cleanMS < minGroupSampleMS || (a.name != "" && b.name != "" && a.name != b.name) {
				continue
			}
			score := cosine(t.Speakers[i].Vector, t.Speakers[j].Vector)
			if score < threshold {
				continue
			}
			shared := false
			for block := range a.blocks {
				if b.blocks[block] {
					shared = true
					break
				}
			}
			if !shared {
				compatible[i][j], compatible[j][i] = true, true
				edges = append(edges, voicePair{j, i, score})
			}
		}
	}
	return groupVoicePairs(t.Speakers, edges, compatible)
}

type voicePair struct {
	a, b  int
	score float64
}

func groupVoicePairs(speakers []speaker, edges []voicePair, compatible []map[int]bool) [][]string {
	slices.SortStableFunc(edges, func(a, b voicePair) int { return cmp.Compare(b.score, a.score) })
	owner := make([]int, len(speakers))
	members := make([][]int, len(speakers))
	for i := range speakers {
		owner[i], members[i] = i, []int{i}
	}
	for _, e := range edges {
		a, b := min(owner[e.a], owner[e.b]), max(owner[e.a], owner[e.b])
		if a != b && allPairsMatch(members[a], members[b], compatible) {
			for _, j := range members[b] {
				owner[j] = a
			}
			members[a] = append(members[a], members[b]...)
			members[b] = nil
		}
	}
	var result [][]string
	for _, group := range members {
		if len(group) < 2 {
			continue
		}
		slices.Sort(group)
		var ids []string
		for _, i := range group {
			ids = append(ids, speakers[i].ID)
		}
		result = append(result, ids)
	}
	return result
}

func allPairsMatch(left, right []int, compatible []map[int]bool) bool {
	for _, i := range left {
		for _, j := range right {
			if !compatible[i][j] {
				return false
			}
		}
	}
	return true
}

// A previously ambiguous match can be recovered if every exemplar in the
// winning group also strongly matches the new voice. All outsiders compete.
func recoverSplitMatch(scores map[string]float64, groups [][]string) (string, float64) {
	pooled := make(map[string]bool)
	for _, group := range groups {
		if slices.ContainsFunc(group, func(id string) bool { return scores[id] < automaticGroupSimilarity }) {
			continue
		}
		for _, id := range group[1:] {
			scores[group[0]] = max(scores[group[0]], scores[id])
			delete(scores, id)
		}
		pooled[group[0]] = true
	}
	id, score, _ := winningVoice(scores)
	if !pooled[id] {
		return "", score
	}
	return id, score
}
