package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAuditUsesIndependentManualVoicesAndRealOverlap(t *testing.T) {
	tr := transcript{ID: "ep", Speakers: []speaker{
		{ID: "check", Vector: []float32{1, 0}}, {ID: "same1", Vector: []float32{0, 1}},
		{ID: "same2", Vector: []float32{0, 1}}, {ID: "other", Vector: []float32{1, 0}},
		{ID: "auto", Vector: []float32{1, 0}}, {ID: "mixed"}, {ID: "suggestion"},
	}, Turns: []span{
		{100, 600, []string{"check", "same1"}}, {700, 900, []string{"check", "same1"}},
		{1000, 3000, []string{"check", "same2"}}, {4000, 9000, []string{"check", "mixed"}},
	}}
	voices := voiceResolution{labels: map[string]annotation{}, candidates: map[string]voiceCandidate{
		"auto": {name: "甲", strong: true}, "suggestion": {name: "甲"},
	}}
	for _, s := range tr.Speakers[:4] {
		name := "甲"
		if s.ID == "other" {
			name = "乙"
		}
		voices.labels[s.ID] = annotation{labelState: labelState{Name: name}}
		voices.references = append(voices.references, voiceReference{name, tr.ID, s.ID, s.Vector})
	}
	voices.labels["mixed"] = annotation{labelState: labelState{Mixed: true}}
	voices.references = append(voices.references, voiceReference{"甲", "previous", "cross", []float32{1, 0}})
	checks := auditLabels(tr, voices)
	a := checks["check"]
	if a == nil || !a.Distant || a.Same.ID == "check" || a.Other.ID != "other" || a.OverlapID != "same2" || a.OverlapTurn != 2 {
		t.Fatal(a)
	}
	if checks["auto"] == nil || checks["mixed"] != nil || checks["suggestion"] != nil || checks["other"].Same != nil {
		t.Fatal(checks)
	}
}

func TestAllReviewTurnsIncludeUntranscribedOverlap(t *testing.T) {
	tr := transcript{ID: "ep", Speakers: []speaker{{ID: "A"}, {ID: "B"}}, Turns: []span{
		{0, 1000, []string{"A", "B"}}, {1200, 2000, []string{"A"}}, {3000, 4000, []string{"B"}},
		{4000, 5000, []string{"A"}}, {6000, 19000, []string{"A"}},
	}, Words: []word{{span{5900, 6500, []string{"A"}}, "発話"}}}
	h := labelReviewHandler(tr, t.TempDir())
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "http://localhost"+path, nil))
		return w
	}
	var turns []auditTurn
	w := get("/r/ep/turns/A")
	if err := json.Unmarshal(w.Body.Bytes(), &turns); err != nil || len(turns) != 4 || !turns[0].Overlap || len(turns[0].Speakers) != 2 || turns[0].Text != "" || turns[3].End != 19000 || turns[3].Index != 4 || turns[3].Text != "発話" {
		t.Fatal(turns, err)
	}
	for _, path := range []string{"/r/ep/turns/X", "/r/stale/turns/A", "/r/ep/audio/A/2?turn=1", "/r/ep/audio/A/9?turn=1"} {
		if w := get(path); w.Code != http.StatusNotFound {
			t.Fatal(path, w.Code)
		}
	}
}
