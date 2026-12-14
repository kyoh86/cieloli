package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestReviewAudioExcerptPadding(t *testing.T) {
	dir := t.TempDir()
	// The browser maps WAV time zero to the start of this decoded range.
	logPath := filepath.Join(dir, "args")
	t.Setenv("REVIEW_FFMPEG_ARGS", logPath)
	t.Setenv("PATH", dir)
	if err := os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$REVIEW_FFMPEG_ARGS\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	tr := transcript{ID: "ep", Source: source{Path: "video.mp4"}, Speakers: []speaker{{ID: "A"}, {ID: "B"}}, Turns: []span{
		{700, 4300, []string{"A"}}, {10000, 11500, []string{"B"}},
	}}
	handler := labelReviewHandler(tr, dir)
	for _, tc := range []struct{ resource, start, duration string }{
		{"A/0?context=1", "0.000", "7.300"}, {"B/0?context=1", "7.000", "7.500"}, {"B/0", "10.000", "1.500"},
	} {
		r := httptest.NewRequest("GET", "http://localhost/r/ep/audio/"+tc.resource, nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		args, err := os.ReadFile(logPath)
		if w.Code != 200 || err != nil || !strings.Contains(string(args), fmt.Sprintf("-ss\n%s\n", tc.start)) || !strings.Contains(string(args), fmt.Sprintf("-t\n%s\n", tc.duration)) {
			t.Fatalf("%s: status %d, decoder arguments %q (%v)", tc.resource, w.Code, args, err)
		}
	}
}

func TestReviewMediaSeeksInOriginalRecording(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "元動画.mp4")
	if err := os.WriteFile(path, []byte("0123456789"), 0600); err != nil {
		t.Fatal(err)
	}
	handler := labelReviewHandler(transcript{ID: "episode", Source: source{Path: path}}, dir)
	get := func(recording string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "http://127.0.0.1/r/"+recording+"/media", nil)
		r.Header.Set("Range", "bytes=5-7")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if w := get("episode"); w.Code != http.StatusPartialContent || w.Header().Get("Content-Range") != "bytes 5-7/10" || w.Header().Get("Content-Type") != "video/mp4" || w.Body.String() != "567" {
		t.Fatal(w.Code, w.Header(), w.Body.String())
	}
	if w := get("other"); w.Code != http.StatusNotFound {
		t.Fatal(w.Code)
	}
}

func TestReviewVoiceExcerpts(t *testing.T) {
	tape := transcript{Source: source{Start: 60000, Language: "ja"}, Processed: 60000,
		Speakers: []speaker{{ID: "S01"}, {ID: "S02"}, {ID: "S03", Sample: 119800}},
		Turns:    []span{{60000, 74000, []string{"S01", "S02"}}, {75000, 86000, []string{"S01"}}, {87000, 90000, []string{"S01"}}, {107000, 109000, []string{"S01"}}},
		Words:    []word{{span{76000, 76800, []string{"S01"}}, "こんにちは"}, {span{84000, 85000, []string{"S01"}}, "範囲外"}}}
	v := reviewVoices(tape)
	if len(v[0].Excerpts) != 3 || !reflect.DeepEqual(v[0].Excerpts[0], voiceExcerpt{timeRange: timeRange{75000, 83000}, Text: "こんにちは", Speakers: []string{"S01"}}) || v[0].Excerpts[1].Start != 107000 || v[0].Excerpts[2].Start != 87000 {
		t.Fatal("single-speaker examples and source offsets", v[0])
	}
	if len(v[1].Excerpts) != 1 || !v[1].Excerpts[0].Overlap || v[2].Excerpts[0].End != 120000 {
		t.Fatal("overlap and representative timestamp fallback", v)
	}
}

func TestLabelReviewSavesIntoExistingVoiceStore(t *testing.T) {
	tape := transcript{ID: "episode", EmbeddingModel: embeddingModel, Speakers: []speaker{{ID: "S01", Vector: []float32{1, 0}}, {ID: "S02"}}}
	dir := t.TempDir()
	serve := func(handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://127.0.0.1:8765"+path, strings.NewReader(body))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	h := labelReviewHandler(tape, dir)
	path := "/r/episode/label/S01"
	if w := serve(h, "POST", path, `{"name":" 常連 ","previous":"","remember":true}`); w.Code != http.StatusNoContent {
		t.Fatal(w.Code, w.Body.String())
	}
	names, err := resolveNames(tape, dir)
	if err != nil || names["S01"] != (identity{Name: "常連"}) {
		t.Fatal(names, err)
	}
	next := tape
	next.ID = "next"
	names, err = resolveNames(next, dir)
	if err != nil || names["S01"] != (identity{Name: "常連", Suggested: true}) {
		t.Fatal(names, err)
	}
	if w := serve(labelReviewHandler(tape, dir), "GET", "/", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"name":"常連"`) {
		t.Fatal("reopen", w.Code)
	}
	if err := label(tape, dir, "S01", "CLIで訂正", true); err != nil {
		t.Fatal(err)
	}
	if w := serve(h, "POST", path, `{"name":"古い画面","previous":"常連"}`); w.Code != 409 {
		t.Fatal("stale answer", w.Code)
	}
	if w := serve(h, "POST", "/r/different/label/S01", `{"name":"別配信","previous":"CLIで訂正"}`); w.Code != 404 {
		t.Fatal("other recording", w.Code)
	}
	if w := serve(h, "POST", "/r/episode/label/S02", `{"name":"候補","previous":"","remember":true}`); w.Code != 400 {
		t.Fatal("missing embedding", w.Code)
	}
	if w := serve(h, "GET", "/r/episode/audio/S01/5", ""); w.Code != 404 {
		t.Fatal("unknown excerpt", w.Code)
	}
	names, err = resolveNames(tape, dir)
	if err != nil || names["S01"].Name != "CLIで訂正" || names["S02"].Name != "" {
		t.Fatal(names, err)
	}
}

func TestMixedReviewExcludesClusterAndCanReopen(t *testing.T) {
	v := []float32{1, 0}
	rec := transcript{ID: "episode", EmbeddingModel: embeddingModel, Speakers: []speaker{{ID: "seed", Vector: v}, {ID: "mixed", Vector: v}, {ID: "unknown", Vector: v}}}
	store := t.TempDir()
	if err := label(rec, store, "seed", "人物", false); err != nil {
		t.Fatal(err)
	}
	if err := label(rec, store, "mixed", "人物", true); err != nil {
		t.Fatal(err)
	}
	h := labelReviewHandler(rec, store)
	post := func(body string, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", "http://127.0.0.1:8765/r/episode/label/mixed", strings.NewReader(body))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
	post(`{"mixed":true,"name":"人物","previous":"人物"}`, 400)
	post(`{"mixed":true,"remember":true,"previous":"人物"}`, 400)
	post(`{"mixed":true,"previous":"人物"}`, 204)
	post(`{"name":"古い回答","previous":""}`, 409)
	res, err := resolveVoices(rec, store)
	if err != nil {
		t.Fatal(err)
	}
	a := res.labels["mixed"]
	c := res.candidates["unknown"]
	if !a.Mixed || a.Name != "" || len(a.Vector) != 0 || res.candidates["mixed"].name != "" || c.strong || c.Supports[0].ID != "seed" || c.Supports[1].ID != "" {
		t.Fatal(res)
	}
	names, err := resolveNames(rec, store)
	if err != nil || !names["mixed"].Mixed || len(confirmedCaptionNames([]string{"mixed"}, names)) != 0 {
		t.Fatal(names, err)
	}
	if bridgeCaptionGap(cue{span{0, 200, []string{"seed"}}, "行き"}, cue{span{200, 350, []string{"seed", "mixed"}}, "ま"}, cue{span{350, 500, []string{"seed"}}, "す"}, names) {
		t.Fatal("mixed fragment assigned to a single named track")
	}
	next := rec
	next.ID = "another"
	there, err := resolveVoices(next, store)
	if err != nil || len(there.labels) != 0 || len(there.candidates) != 0 {
		t.Fatal("mixed ref exported", there, err)
	}
	if err := matchSpeakers(rec, store, true); err != nil {
		t.Fatal(err)
	}
	post(`{"previous":"","previousMixed":true}`, 204)
	res, err = resolveVoices(rec, store)
	if _, ok := res.labels["mixed"]; err != nil || ok || res.candidates["mixed"].name != "人物" {
		t.Fatal("reopen", res, err)
	}
}
