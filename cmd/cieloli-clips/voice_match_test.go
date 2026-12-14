package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestLocalVoiceConsensus(t *testing.T) {
	store := t.TempDir()
	rec := transcript{ID: "ep", EmbeddingModel: embeddingModel}
	for _, id := range []string{"A", "B", "match", "co-speaks", "tie1", "tie2"} {
		rec.Speakers = append(rec.Speakers, speaker{ID: id, Vector: []float32{1, 0}})
	}
	rec.Speakers = append(rec.Speakers, speaker{ID: "other", Vector: []float32{0, 1}}, speaker{ID: "missing"})
	rec.Turns = []span{{100, 200, []string{"A", "co-speaks"}}, {300, 400, []string{"tie1", "tie2"}}}
	for id, name := range map[string]string{"A": "花子", "B": "花子", "other": "太郎"} {
		if err := label(rec, store, id, name, false); err != nil {
			t.Fatal(err)
		}
	}
	res, err := resolveVoices(rec, store)
	if err != nil {
		t.Fatal(err)
	}
	if c := res.candidates["match"]; c.name != "花子" || !c.strong || c.Supports[0].ID == c.Supports[1].ID {
		t.Fatal(c)
	}
	if res.candidates["co-speaks"].name != "" || res.candidates["missing"].name != "" || res.candidates["tie1"].strong || res.candidates["tie2"].strong {
		t.Fatal(res.candidates)
	}
	if err := matchSpeakers(rec, store, false); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store, "ep-match.json")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("preview persisted a label", err)
	}
	if err := matchSpeakers(rec, store, true); err != nil {
		t.Fatal(err)
	}
	if err := matchSpeakers(rec, store, true); err != nil {
		t.Fatal(err)
	}
	res, err = resolveVoices(rec, store)
	if err != nil {
		t.Fatal(err)
	}
	if a := res.labels["match"]; a.Name != "花子" || a.Match == nil || len(a.Vector) > 0 || len(res.labels) != 4 {
		t.Fatal(res.labels)
	}
	if err := label(rec, store, "B", "別人", false); err != nil {
		t.Fatal(err)
	}
	res, err = resolveVoices(rec, store)
	if err != nil {
		t.Fatal(err)
	}
	if res.candidates["tie1"].name != "" {
		t.Fatal("conflicting names should suppress a suggestion")
	}
	if err := label(rec, store, "match", "修正", false); err != nil {
		t.Fatal(err)
	}
	res, err = resolveVoices(rec, store)
	if err != nil || res.labels["match"].Match != nil {
		t.Fatal("manual correction", err)
	}
}

func TestRememberedPersonAcrossRecordings(t *testing.T) {
	store := t.TempDir()
	first := transcript{ID: "one", EmbeddingModel: embeddingModel, Speakers: []speaker{{ID: "S01", Vector: []float32{1, 0}}}}
	second := first
	second.ID = "two"
	target := first
	target.ID = "three"
	for _, rec := range []transcript{first, second} {
		if err := label(rec, store, "S01", "常連", true); err != nil {
			t.Fatal(err)
		}
	}
	res, err := resolveVoices(target, store)
	if err != nil || res.identity("S01") != (identity{Name: "常連"}) {
		t.Fatal(res, err)
	}
	pair := res.candidates["S01"].Supports
	if pair[0].Recording == pair[1].Recording || pair[0].ID != "S01" || pair[1].ID != "S01" {
		t.Fatal("separate recordings must count as independent samples", pair)
	}
	handler := labelReviewHandler(target, store)
	r := httptest.NewRequest("GET", "http://localhost/r/three/voices", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	var rows []reviewVoice
	if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil || len(rows) != 1 || !rows[0].Automatic || rows[0].Name != "常連" || rows[0].StoredName != "" || rows[0].Reference != "" {
		t.Fatal(rows, err)
	}
	if err := matchSpeakers(target, store, true); err != nil {
		t.Fatal(err)
	}
	if err := label(second, store, "S01", "別人", true); err != nil {
		t.Fatal(err)
	}
	res, err = resolveVoices(target, store)
	if err != nil || res.identity("S01") != (identity{}) {
		t.Fatal("old automatic decision survived a human correction", res, err)
	}
	if err := matchSpeakers(target, store, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(store, "three-S01.json")); !os.IsNotExist(err) {
		t.Fatal("stale automatic label", err)
	}
}

func TestMatchBlockAgainstKnownPerson(t *testing.T) {
	v := []float32{1, 0}
	profiles := []speaker{{ID: "S01", Vector: v}, {ID: "S43", Vector: []float32{0.99, 0.01}}}
	r := voiceResolution{labels: map[string]annotation{
		"S01": {labelState: labelState{Name: "同じ人"}},
		"S43": {labelState: labelState{Name: "同じ人"}},
	}}
	if id, _, _ := bestMatch(v, profiles, r, "同じ人", nil); id != "S01" {
		t.Fatal("same person's two profiles competed", id)
	}
	if id, _, _ := bestMatch(v, profiles, r, "", nil); id != "" {
		t.Fatal("pooled profiles without independent consensus", id)
	}
	r.labels["S43"] = annotation{labelState: labelState{Name: "別人"}}
	if id, _, _ := bestMatch(v, profiles, r, "同じ人", nil); id != "" {
		t.Fatal("ignored competing speaker", id)
	}
	r.labels["S01"] = annotation{labelState: labelState{Mixed: true}}
	if id, _, _ := bestMatch(v, profiles[:1], r, "", nil); id != "" {
		t.Fatal("reused a mixed ID", id)
	}
}

func TestMixedIDDoesNotCompeteInBlockMatching(t *testing.T) {
	v := []float32{1, 0}
	res := voiceResolution{labels: map[string]annotation{"S02": {labelState: labelState{Mixed: true}}}}
	in := []blockVoice{{local: 0, profile: speaker{Vector: v}, cleanMS: 4000}}
	tr := transcript{Speakers: []speaker{{ID: "S01", Vector: []float32{1, 0.1}}, {ID: "S02", Vector: v}}}
	if id := matchBlockProfiles(in, &tr, res, nil)[0]; id != "S01" {
		t.Fatal("mixed runner-up masked a usable ID", id)
	}
	tr.Speakers = append(tr.Speakers, speaker{ID: "S03", Vector: []float32{1, 0.12}})
	if id := matchBlockProfiles(in, &tr, res, [][]string{{"S01", "S03"}})[0]; id != "S01" {
		t.Fatal("mixed outsider masked a matching group", id)
	}
}

func TestMixedFlagOverridesStoredVoiceEvidence(t *testing.T) {
	store := t.TempDir()
	v := []float32{1, 0}
	tr := transcript{ID: "old", EmbeddingModel: embeddingModel, Speakers: []speaker{{ID: "S01", Vector: v}}}
	stale := annotation{Recording: tr.ID, Speaker: "S01", Model: embeddingModel, labelState: labelState{Name: "旧名", Mixed: true}, Vector: v, LocalVector: v, Match: &matchEvidence{}}
	if err := saveJSON(filepath.Join(store, "old-S01.json"), stale); err != nil {
		t.Fatal(err)
	}
	if err := matchSpeakers(tr, store, true); err != nil {
		t.Fatal(err)
	}
	res, err := resolveVoices(tr, store)
	if err != nil || res.identity("S01") != (identity{Mixed: true}) || len(res.references) != 0 {
		t.Fatal("mixed flag was lost", res, err)
	}
	tr.ID = "new"
	res, err = resolveVoices(tr, store)
	if err != nil || len(res.references) != 0 || len(res.candidates) != 0 {
		t.Fatal("mixed exemplar crossed recordings", res, err)
	}
}

func TestSoloVoiceAudioContainsOnlyTargetSamples(t *testing.T) {
	parts := []interval{
		{0, 600, []int{3}}, {600, 2500, []int{3, 4, 5}}, {2500, 4000, []int{4}},
		{4000, 4900, []int{3}}, {4900, 5100, []int{3}},
	}
	pcm := make([]float32, 5100*16)
	for i, p := range parts {
		for j := p.start * 16; j < p.end*16; j++ {
			pcm[j] = float32(i + 1)
		}
	}
	audio, sample := soloVoiceAudio(pcm, parts, 3)
	if len(audio) != 1500*16 || sample != 4000 {
		t.Fatal("expected the longest solo clip followed by the shorter one", len(audio), sample)
	}
	for j, v := range audio {
		if (j < 900*16 && v != 4) || (j >= 900*16 && v != 1) {
			t.Fatal("unexpected PCM in reference", j, v)
		}
	}
	if overlap, _ := soloVoiceAudio(pcm, parts, 5); len(overlap) != 0 {
		t.Fatal("overlap-only ID produced reference audio")
	}
}

func TestStoredEmbeddingRequiresSoloSample(t *testing.T) {
	dir := t.TempDir()
	v := []float32{1, 0}
	tr := transcript{Version: 1, ID: "ep", EmbeddingModel: embeddingModel, Speakers: []speaker{
		{ID: "valid", Sample: 2000, Vector: v}, {ID: "overlap", Vector: v},
		{ID: "wrong", Sample: 2000, Vector: v}, {ID: "missing", Sample: 4000, Vector: v},
	}, Turns: []span{{0, 2000, []string{"valid", "overlap"}}, {2000, 3500, []string{"valid"}}}}
	path := filepath.Join(dir, "transcript.json")
	if err := saveJSON(path, tr); err != nil {
		t.Fatal(err)
	}
	tr, err := loadTranscript(path)
	if err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(dir, "voices")
	for _, s := range tr.Speakers {
		if err := label(tr, store, s.ID, s.ID, true); (err == nil) != (s.ID == "valid") {
			t.Fatalf("remember %s: %v", s.ID, err)
		}
		if s.ID != "valid" {
			if err := label(tr, store, s.ID, s.ID, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	res, err := resolveVoices(tr, store)
	if err != nil || len(res.references) != 1 || res.references[0].id != "valid" {
		t.Fatal("expected exactly one local reference", res.references, err)
	}
}
func TestDoNotPropagateAutoMatches(t *testing.T) {
	v := []float32{1, 0}
	rec := transcript{ID: "one", EmbeddingModel: embeddingModel, Speakers: []speaker{{ID: "seed", Vector: v}, {ID: "auto", Vector: v}, {ID: "target", Vector: v}}}
	store := t.TempDir()
	if err := label(rec, store, "seed", "一人", false); err != nil {
		t.Fatal(err)
	}
	if err := saveJSON(filepath.Join(store, "one-auto.json"), annotation{Recording: "one", Speaker: "auto", labelState: labelState{Name: "一人"}, Match: &matchEvidence{}}); err != nil {
		t.Fatal(err)
	}
	res, err := resolveVoices(rec, store)
	c := res.candidates["target"]
	if err != nil || c.name != "一人" || c.strong || c.Supports[1].ID != "" {
		t.Fatal("only explicit references count", c, err)
	}
	rec.ID = "two"
	res, err = resolveVoices(rec, store)
	if err != nil || len(res.candidates) != 0 {
		t.Fatal("local-only labels leaked to another recording", res, err)
	}
}

func TestVoiceConsensusScoreBoundaries(t *testing.T) {
	v := []float32{1, 0}
	test := func(refs ...voiceReference) voiceCandidate { return matchVoice(v, refs) }
	sem := voiceReference{"同じ", "one", "A", []float32{1, 0}}
	if test(sem, voiceReference{"同じ", "one", "B", []float32{0.7, 0.714}}).strong {
		t.Fatal("second local score too low")
	}
	if test(sem, voiceReference{"同じ", "one", "B", v}, voiceReference{"競合", "one", "C", []float32{0.9, 0.436}}).strong {
		t.Fatal("runner-up too close")
	}
	if test(sem, voiceReference{"同じ", "one", "A", v}).strong {
		t.Fatal("same recording and speaker counted twice")
	}
	if test(sem, voiceReference{"別人", "one", "B", v}).name != "" {
		t.Fatal("ambiguous winner")
	}
}

func TestReanalysisUsesLocalSamplesOnlyForSameVideo(t *testing.T) {
	store := t.TempDir()
	v := []float32{1, 0}
	old := transcript{ID: "original", Source: source{Path: "/video.mp4", Bytes: 400, Modified: 100}, EmbeddingModel: embeddingModel,
		Speakers: []speaker{{ID: "S01", Sample: 1000, Vector: v}, {ID: "S02", Sample: 9000, Vector: v}}}
	// Legacy local labels have no embedding. Recover both from the original transcript.
	for _, s := range old.Speakers {
		a := annotation{Recording: old.ID, Model: embeddingModel, Speaker: s.ID, labelState: labelState{Name: "常連"}}
		if err := saveJSON(filepath.Join(store, old.ID+"-"+s.ID+".json"), a); err != nil {
			t.Fatal(err)
		}
	}
	if err := indexPreviousSamples(old, store); err != nil {
		t.Fatal(err)
	}
	next := old
	next.ID = "new"
	next.Speakers = []speaker{{ID: "S20", Sample: 1000, Vector: v}, {ID: "S21", Sample: 11000, Vector: v}, {ID: "S01", Vector: []float32{0, 1}}}
	res, err := resolveVoices(next, store)
	if err != nil || res.identity("S21") != (identity{Name: "常連"}) || res.identity("S01") != (identity{}) {
		t.Fatal("expected voice matching independently of ID reuse", res, err)
	}
	if err := label(next, store, "S20", "常連", false); err != nil {
		t.Fatal(err)
	}
	// Retire the second original sample. Re-labeling the first excerpt in a
	// new analysis does not supply a second independent vote.
	if err := saveLabel(old, store, "S02", labelState{Mixed: true}, false, nil); err != nil {
		t.Fatal(err)
	}
	res, err = resolveVoices(next, store)
	if err != nil || res.identity("S21") != (identity{Name: "常連", Suggested: true}) {
		t.Fatal("same excerpt counted twice", res, err)
	}
	next.ID = "replacement"
	next.Source.Modified++
	res, err = resolveVoices(next, store)
	if err != nil || len(res.references) != 0 {
		t.Fatal("local samples shared with another version of the video", err)
	}
}
