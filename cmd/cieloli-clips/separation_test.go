package main

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestCaptionPriorityAndOverlapSelection(t *testing.T) {
	tr := transcript{Speakers: []speaker{{ID: "A"}, {ID: "B"}, {ID: "C"}, {ID: "D"}}, Turns: []span{
		{0, 2000, []string{"A", "B"}}, {2100, 2600, []string{"A", "C"}},
		{3000, 6000, []string{"A", "B", "D"}}, {6500, 8000, []string{"B", "D"}},
	}, Words: []word{{span{0, 100, []string{"A"}}, "１２３４５６７"}, {span{100, 300, []string{"B", "C"}}, "１２３４"}, {span{300, 400, []string{"D"}}, "１"}}}
	rows := reviewVoices(tr)
	// 7/12, 2/12, 2/12, 1/12. The fourth profile stays accessible outside the priority queue.
	if !rows[0].Priority || !rows[1].Priority || !rows[2].Priority || rows[3].Priority || rows[1].CaptionWeight != 2 {
		t.Fatalf("bad caption priority: %+v", rows)
	}
	if rows[0].OverlapTurn == nil || *rows[0].OverlapTurn != 0 || rows[2].OverlapTurn != nil || *rows[3].OverlapTurn != 3 {
		t.Fatal("split selection", rows)
	}
	for _, row := range rows {
		for _, clip := range row.Excerpts {
			if clip.PairTurn != nil && (tr.Turns[*clip.PairTurn].Start != clip.Start || !canSeparate(tr.Turns[*clip.PairTurn])) {
				t.Fatal(row)
			}
		}
	}
	tr.Words = nil
	for _, row := range reviewVoices(tr) {
		if !row.Priority {
			t.Fatal("no transcript text", row)
		}
	}
}

func TestExplicitSeparatedReference(t *testing.T) {
	dir := t.TempDir()
	tr := transcript{ID: "episode", EmbeddingModel: embeddingModel, Source: source{Path: "/original.mp4", Bytes: 200, Modified: 1},
		Speakers: []speaker{{ID: "A", Sample: 1500, Vector: []float32{0, 1}}, {ID: "B"}, {ID: "C", Vector: []float32{1, 0}}},
		Turns:    []span{{100, 1300, []string{"A", "B"}}}}
	state := labelState{Name: "人物"}
	selection := &reviewedSample{separatedSample{0, 2}, speaker{ID: "A", Sample: 100, Vector: []float32{1, 0}}}
	if err := saveReviewedLabel(tr, dir, "A", state, false, nil, selection); err != nil {
		t.Fatal(err)
	}
	check := func(run transcript, refs int) voiceResolution {
		t.Helper()
		v, err := resolveVoices(run, dir)
		if err != nil || len(v.references) != refs {
			t.Fatal(run.ID, err, len(v.references), refs)
		}
		for _, r := range v.references {
			if !slices.Equal(r.vector, selection.profile.Vector) {
				t.Fatal("used unreviewed audio", r)
			}
		}
		return v
	}
	v := check(tr, 1)
	if v.labels["A"].Sample != 100 || v.labels["A"].Separated.Channel != 2 || v.candidates["C"].strong {
		t.Fatal(v)
	}
	same := tr
	same.ID = "rerun"
	check(same, 1)
	other := same
	other.Source.Path = "/other.mp4"
	check(other, 0)
	if err := label(tr, dir, "A", state.Name, true); err != nil {
		t.Fatal(err)
	}
	check(other, 1)
	if err := saveLabel(tr, dir, "A", labelState{Mixed: true}, false, &state); err != nil {
		t.Fatal(err)
	}
	check(tr, 0)
	check(other, 0)
}

func TestRejectUnrelatedSeparatedReference(t *testing.T) {
	tr := transcript{ID: "e", EmbeddingModel: embeddingModel, Speakers: []speaker{{ID: "A"}, {ID: "B"}, {ID: "C"}}, Turns: []span{{0, 1500, []string{"A", "B"}}, {1500, 3000, []string{"C"}}}}
	h := labelReviewHandler(tr, t.TempDir())
	for _, tc := range []struct {
		id string
		s  separatedSample
	}{{"C", separatedSample{0, 1}}, {"A", separatedSample{-1, 1}}, {"A", separatedSample{0, 3}}, {"C", separatedSample{1, 1}}} {
		data, _ := json.Marshal(map[string]any{"name": "人物", "previous": "", "separated_sample": tc.s})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "http://localhost/r/e/label/"+tc.id, strings.NewReader(string(data))))
		if w.Code != 400 {
			t.Fatal(tc, w.Code, w.Body.String())
		}
	}
}
