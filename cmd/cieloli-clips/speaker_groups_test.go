package main

import (
	"math"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestReviewGroupsRequireAllPairsAndSeparateBlocks(t *testing.T) {
	voice := func(angle float64) []float32 {
		r := angle * math.Pi / 180
		return []float32{float32(math.Cos(r)), float32(math.Sin(r))}
	}
	rec := transcript{Source: source{Start: 12000}}
	add := func(id string, angle float64, block, duration int64) {
		start := rec.Source.Start + block*blockMS + 1000
		rec.Speakers = append(rec.Speakers, speaker{ID: id, Vector: voice(angle), Sample: start})
		rec.Turns = append(rec.Turns, span{start, start + duration, []string{id}})
	}
	add("A", 0, 0, 4000)
	add("B", 20, 1, 4000)
	add("C", 50, 2, 4000) // B-C match, A-C do not.
	add("mixed", 0, 3, 4000)
	add("named", 0, 4, 4000)
	add("brief", 0, 5, 2000)
	add("other", 0, 6, 4000)
	rec.Turns = append(rec.Turns, span{13000, 14000, []string{"other", "A"}}, span{blockMS + 13000, blockMS + 14000, []string{"other", "B"}})
	res := voiceResolution{labels: map[string]annotation{"mixed": {labelState: labelState{Mixed: true}}, "named": {labelState: labelState{Name: "既知"}}}}
	if got := speakerGroups(rec, res, reviewGroupSimilarity); !reflect.DeepEqual(got, [][]string{{"A", "B"}}) {
		t.Fatal(got)
	}
	res.candidates = map[string]voiceCandidate{"A": {name: "甲"}, "B": {name: "乙"}, "C": {name: "甲"}}
	if got := speakerGroups(rec, res, reviewGroupSimilarity); len(got) != 0 {
		t.Fatal("conflicting name suggestions", got)
	}
}

func TestExistingTranscriptGetsProvisionalGroupWithoutAStore(t *testing.T) {
	tape := transcript{ID: "recording", EmbeddingModel: embeddingModel,
		Speakers: []speaker{{ID: "S01", Vector: []float32{1, 0}}, {ID: "S04", Sample: blockMS, Vector: []float32{1, 0}}},
		Turns:    []span{{0, 5000, []string{"S01"}}, {blockMS, blockMS + 5000, []string{"S04"}}},
	}
	store := filepath.Join(t.TempDir(), "voices")
	names, err := resolveNames(tape, store)
	if err != nil || names["S04"].Group != "S01" || names["S01"].Group != "S01" || !strings.Contains(who([]string{"S04"}, names), "同一話者候補 S01") || len(confirmedCaptionNames([]string{"S04"}, names)) != 0 {
		t.Fatal(names, err)
	}
	tape.Words = []word{{span{0, 100, []string{"S01", "S04"}}, "重なり"}}
	names, err = resolveNames(tape, store)
	if err != nil || names["S04"].Group != "" {
		t.Fatal("overlap in words", names, err)
	}
	tape.Words = nil
	if err := saveLabel(tape, store, "S04", labelState{Mixed: true}, false, nil); err != nil {
		t.Fatal(err)
	}
	names, err = resolveNames(tape, store)
	if err != nil || !names["S04"].Mixed || names["S01"].Group != "" {
		t.Fatal(names, err)
	}
}

func TestRecoverAmbiguousAnonymousSpeaker(t *testing.T) {
	profiles := []speaker{{ID: "S01", Vector: []float32{1, 0}}, {ID: "S02", Vector: []float32{0.999, 0.03}}}
	group := [][]string{{"S01", "S02"}}
	run := func(extra []speaker, incoming ...blockVoice) map[int]string {
		rec := transcript{Speakers: append(append([]speaker{}, profiles...), extra...)}
		return matchBlockProfiles(incoming, &rec, voiceResolution{}, group)
	}
	in := blockVoice{local: 1, profile: speaker{Vector: []float32{1, 0}}, cleanMS: 4000}
	if id := run(nil, in)[1]; id != "S01" {
		t.Fatal("failed to reuse split ID", id)
	}
	other := speaker{ID: "S03", Vector: []float32{0.98, 0.2}}
	if id := run([]speaker{other}, in)[1]; id != "S04" {
		t.Fatal("ignored outsider", id)
	}
	second := in
	second.local = 2
	got := run(nil, in, second)
	if got[1] == got[2] || got[1] == "S01" || got[2] == "S01" {
		t.Fatal("two local voices claimed the group", got)
	}
	in.cleanMS = 1000
	if id := run(nil, in)[1]; id != "S03" {
		t.Fatal("reused from short sample", id)
	}
}
