package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
)

func TestLibraryDiscoveryAndRecordingIdentity(t *testing.T) {
	src, data := t.TempDir(), t.TempDir()
	l, err := openLibrary(data, src)
	if err != nil {
		t.Fatal(err)
	}
	put := func(name, content string) string {
		path := filepath.Join(src, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	first := put("series A/【録画】テスト #545.MP4", "first")
	all, err := l.recordings()
	if err != nil || len(all) != 1 || all[0].Episode != "545" || all[0].State() != "未解析" {
		t.Fatal(all, err)
	}
	key := all[0].ID
	put("series B/第545回.mkv", "second")
	put("番外編.webm", "third")
	if _, err := l.find("545"); err == nil {
		t.Fatal("ambiguous episode")
	}
	if r, err := l.find(first); err != nil || r.ID != key {
		t.Fatal(r, err)
	}
	r, err := l.find("番外編.webm")
	if err != nil || r.Episode != "" || r.Title != "番外編" {
		t.Fatal(r, err)
	}
	h := transcript{Version: 1, ID: "original", EmbeddingModel: embeddingModel, Source: source{Path: first, Bytes: all[0].Bytes, Modified: all[0].Modified}, Complete: true}
	legacy := filepath.Join(data, "older", "session", "transcript.json")
	if err := saveJSON(legacy, h); err != nil {
		t.Fatal(err)
	}
	opened, err := l.find(key)
	if err != nil || opened.Work != filepath.Dir(legacy) || !opened.Transcript.Complete {
		t.Fatal(opened, err)
	}
	put("series A/【録画】テスト #545.MP4", "replacement")
	opened, err = l.find(first)
	if err != nil || opened.ID == key || opened.Transcript.Complete {
		t.Fatal("stale transcript after replacement", opened, err)
	}
}

func TestLibraryWorkflowReuseAndExplicitRegeneration(t *testing.T) {
	ctx := context.Background()
	src, data := t.TempDir(), t.TempDir()
	video := filepath.Join(src, "演習 #32.mp4")
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg unavailable")
	}
	if b, err := exec.Command("ffmpeg", "-nostdin", "-loglevel", "error", "-f", "lavfi", "-i", "color=c=blue:size=64x64:rate=30", "-f", "lavfi", "-i", "anullsrc=r=16000:cl=mono", "-t", "3", "-c:v", "mpeg4", "-c:a", "aac", video).CombinedOutput(); err != nil {
		t.Fatal(err, string(b))
	}
	l, err := openLibrary(data, src)
	if err != nil {
		t.Fatal(err)
	}
	r, err := l.find("32")
	if err != nil {
		t.Fatal(err)
	}
	tr := transcript{Version: 1, ID: "different-from-library-key", EmbeddingModel: embeddingModel, ASRModel: "2b", Diarizer: nemotronModel, Source: source{Path: r.Path, Bytes: r.Bytes, Modified: r.Modified, Language: "ja"}, Processed: 3000, Complete: true, Speakers: []speaker{{ID: "S01"}}, Words: []word{{span{100, 500, []string{"S01"}}, "こんにちは"}, {span{1800, 2100, []string{"S01"}}, "またね"}}}
	tr.Words[0].Text = "こんにちはシャラク"
	if err := saveJSON(filepath.Join(r.Work, "transcript.json"), tr); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	var fail atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req struct {
			Text struct{ Format struct{ Name string } }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		answer := `{"continues_previous":false,"topics":[{"first":1,"evidence":1,"title":"挨拶","summary":"挨拶をする。"},{"first":2,"evidence":2,"title":"帰宅","summary":"家に帰る。"}]}`
		if req.Text.Format.Name == "recording_chapters" {
			if fail.Load() {
				http.Error(w, "temporary failure", 500)
				return
			}
			answer = `{"chapters":[{"first":1,"title":"会話"},{"first":2,"title":"帰り道"}]}`
		}
		if req.Text.Format.Name == "subtitle_proof" {
			answer = `{"replacements":[{"cue":1,"from":"シャラク","to":"写洛"}],"boundaries":[]}`
		}
		json.NewEncoder(w).Encode(map[string]any{"status": "completed", "usage": map[string]int{"input_tokens": 50, "output_tokens": 10}, "output": []any{map[string]any{"type": "message", "content": []any{map[string]any{"type": "output_text", "text": answer}}}}})
	}))
	defer server.Close()
	l.endpoint = server.URL
	t.Setenv("OPENAI_API_KEY", "local-test")
	t.Run("individual steps stop at their own output", func(t *testing.T) {
		single, err := openLibrary(t.TempDir(), src)
		if err != nil {
			t.Fatal(err)
		}
		single.endpoint = server.URL
		fresh := func() recording {
			t.Helper()
			rec, err := single.find("32")
			if err != nil {
				t.Fatal(err)
			}
			return rec
		}
		run := func(action string) {
			t.Helper()
			job, err := single.prepareJob(ctx, fresh(), action, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := job(); err != nil {
				t.Fatal(err)
			}
		}
		for _, action := range []string{"match", "topics", "chapters", "proofread", "export"} {
			if _, err := single.prepareJob(ctx, fresh(), action, nil); err == nil {
				t.Fatalf("accepted %s without input", action)
			}
		}
		rec := fresh()
		if err := saveJSON(filepath.Join(rec.Work, "transcript.json"), tr); err != nil {
			t.Fatal(err)
		}
		allowed := func(action string, state string, disabled bool) {
			t.Helper()
			steps, err := recordingSteps(fresh(), nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range steps {
				if s.Action == action {
					if s.State != state || s.Disabled != disabled {
						t.Fatalf("%s got %+v", action, s)
					}
					return
				}
			}
			t.Fatalf("missing step %s", action)
		}
		allowed("transcribe", "処理済み", true)
		allowed("match", "未処理", false)
		allowed("topics", "未処理", false)
		allowed("chapters", "未処理", true)
		run("transcribe")
		allowed("match", "未処理", false)
		run("match")
		allowed("match", "処理済み", false)
		if fresh().Topics.Complete || calls.Load() != 0 {
			t.Fatal("local step started topics")
		}
		run("topics")
		run("topics")
		if !fresh().Topics.Complete || fresh().Chapters.Complete || calls.Load() != 1 {
			t.Fatal("topic step regenerated or started chapters", calls.Load())
		}
		allowed("chapters", "未処理", false)
		run("chapters")
		run("chapters")
		allowed("chapters", "処理済み", true)
		if calls.Load() != 2 {
			t.Fatal("chapter request count", calls.Load())
		}
		if _, err := os.Stat(filepath.Join(rec.Work, "premiere")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("chapter step wrote an export", err)
		}
		run("export")
		if _, err := os.Stat(filepath.Join(rec.Work, "premiere", "timeline.xml")); err != nil || calls.Load() != 2 {
			t.Fatal("individual export", err, calls.Load())
		}
		allowed("proofread", "未処理", false)
		web := libraryWeb{ctx: ctx, l: single}
		handler := web.handler()
		req := httptest.NewRequest("POST", "http://localhost"+rec.Base()+"/jobs", strings.NewReader("action=proof-selection&chapter=C01"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, req)
		if reply.Code != 303 {
			t.Fatal(reply.Code, reply.Body.String())
		}
		web.jobs.Wait()
		allowed("proofread", "一部校正済み", false)
		if calls.Load() != 3 {
			t.Fatal("selected chapter ran extra requests", calls.Load())
		}
		for view, want := range map[string]string{"proofread": "<del>こんにちはシャラク</del>", "proofread.srt": "こんにちは写洛", proofFile: `"after":"こんにちは写洛"`, "transcript.srt": "こんにちはシャラク", "transcript.json": "こんにちはシャラク"} {
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, httptest.NewRequest("GET", "http://localhost"+rec.Base()+"/"+view, nil))
			if resp.Code != 200 || !strings.Contains(resp.Body.String(), want) {
				t.Fatal(view, resp.Code, want)
			}
		}
		run("export")
		if b, err := os.ReadFile(filepath.Join(rec.Work, "premiere", "captions.srt")); err != nil || !strings.Contains(string(b), "こんにちは写洛") || !strings.Contains(string(b), "またね") {
			t.Fatal(string(b), err)
		}
		if err := label(tr, single.Voices, "S01", "確認済み話者", false); err != nil {
			t.Fatal(err)
		}
		job, err := single.prepareJob(ctx, fresh(), "export", []string{"C01"})
		if err != nil {
			t.Fatal(err)
		}
		if err := job(); err != nil {
			t.Fatal(err)
		}
		track, err := os.ReadFile(filepath.Join(rec.Work, "premiere-C01", speakerTracksDir, "01-確認済み話者.srt"))
		if err != nil || !strings.Contains(string(track), "こんにちは写洛") || strings.Contains(string(track), "確認済み話者") || strings.Contains(string(track), "またね") {
			t.Fatal(string(track), err)
		}
		run("proofread")
		if err := libraryCommand(ctx, []string{"library", "proofread", "-source", src, "-data", single.Data, "32", "C01"}); err != nil {
			t.Fatal(err)
		}
		allowed("proofread", "処理済み", true)
		if calls.Load() != 4 {
			t.Fatal("proofread should bill once per chapter", calls.Load())
		}
	})
	calls.Store(0)
	start := func(action string, ids ...string) error {
		r, err := l.find("32")
		if err != nil {
			return err
		}
		task, err := l.prepareJob(ctx, r, action, ids)
		if err != nil {
			return err
		}
		if _, err := l.prepareJob(ctx, r, "analyze", nil); !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Fatalf("duplicate admitted: %v", err)
		}
		return task()
	}
	if err := start("run"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 4 {
		t.Fatal(calls.Load())
	}
	if err := label(tr, l.Voices, "S01", "人物A", false); err != nil {
		t.Fatal(err)
	}
	if err := start("run"); err != nil {
		t.Fatal(err)
	}
	if err := start("export", "C02"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 4 {
		t.Fatal("offline actions charged", calls.Load())
	}
	p := filepath.Join(r.Work, "premiere-C02", speakerTracksDir, "01-人物A.srt")
	if s, err := os.ReadFile(p); err != nil || !strings.Contains(string(s), "またね") || strings.Contains(string(s), "人物A") {
		t.Fatal(string(s), err)
	}
	fail.Store(true)
	if err := start("retopic"); err == nil {
		t.Fatal("missing API failure")
	}
	r, err = l.find("32")
	if err != nil || r.Edition.Active != "" || r.Edition.Pending == "" || !r.Chapters.Complete {
		t.Fatal("previous edition lost", r, err)
	}
	if calls.Load() != 6 {
		t.Fatal(calls.Load())
	}
	fail.Store(false)
	if err := start("retopic"); err != nil {
		t.Fatal(err)
	}
	r, err = l.find("32")
	if err != nil || r.Edition.Active == "" || r.Edition.Pending != "" || !r.Chapters.Complete || calls.Load() != 7 {
		t.Fatal(r, err, calls.Load())
	}
	book, err := readBook(r)
	if err != nil || !strings.Contains(book.Chapters[0].Topics[0].Evidence[0].Speaker, "人物A") {
		t.Fatal(book, err)
	}
	if _, err := os.Stat(filepath.Join(r.Work, "premiere", "timeline.xml")); err != nil {
		t.Fatal(err)
	}
	web := libraryWeb{ctx: ctx, l: l}
	handler := web.handler()
	post := func(form string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "http://localhost"+r.Base()+"/jobs", strings.NewReader(form))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		return out
	}
	if w := post("action=selection&chapter=C02"); w.Code != 409 {
		t.Fatal("stale chapter selection", w.Code)
	}
	if w := post("action=selection&edition=" + r.Edition.Active); w.Code != 400 {
		t.Fatal("empty selection", w.Code)
	}
	if w := post("action=selection&chapter=C02&edition=" + r.Edition.Active); w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	web.jobs.Wait()
	if _, err := os.Stat(filepath.Join(r.output(), "premiere-C02", "timeline.xml")); err != nil {
		t.Fatal(err)
	}
	// A fresh analysis must reach the inference step even on a finished recording.
	get := func(view string) *httptest.ResponseRecorder {
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, httptest.NewRequest("GET", "http://localhost"+r.Base()+view, nil))
		return out
	}
	if out := get(""); out.Code != 200 || !strings.Contains(out.Body.String(), `value="reanalyze"`) {
		t.Fatal("missing reanalysis button on completed recording", out.Code)
	}
	t.Setenv("CIELOLI_RUNTIME", t.TempDir())
	if w := post("action=reanalyze"); w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	web.jobs.Wait()
	before := r
	r, err = l.find("32")
	if err != nil || r.Job.Error == "" || r.Job.Stage != "文字起こし・話者分離" || r.Edition.PendingAnalysis == "" || r.Transcript.ID != tr.ID || !r.Chapters.Complete || r.output() != before.output() {
		t.Fatal("failed reanalysis changed the active results or skipped inference", r, err)
	}
	// Resume a run whose GPU checkpoint completed immediately before interruption.
	next := tr
	next.ID = "fresh-transcript"
	checkpointDir := filepath.Join(r.Work, analysisVersions, r.Edition.PendingAnalysis)
	if err := saveJSON(filepath.Join(checkpointDir, "transcript.json"), next); err != nil {
		t.Fatal(err)
	}
	r, err = l.find("32")
	if err != nil || r.Transcript.ID != tr.ID || r.Reanalyzed != next.Processed {
		t.Fatal("unpublished checkpoint selected", r, err)
	}
	if w := post("action=reanalyze"); w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	web.jobs.Wait()
	r, err = l.find("32")
	if err != nil || r.Job.Error != "" || r.Transcript.ID != next.ID || !r.Transcript.Complete || r.Edition.PendingAnalysis != "" || r.analysisDir() != checkpointDir || r.Topics.Complete || r.Chapters.Complete || calls.Load() != 7 {
		t.Fatal("did not publish a separate offline analysis", r, err, calls.Load())
	}
	if out := get("/transcript.json"); out.Code != 200 || !strings.Contains(out.Body.String(), next.ID) {
		t.Fatal("downloaded an old transcript", out.Code)
	}
	if _, err := os.Stat(filepath.Join(checkpointDir, "transcript.srt")); err != nil {
		t.Fatal("missing reanalyzed SRT", err)
	}
	if b, err := readBook(before); err != nil || b.TranscriptID != tr.ID {
		t.Fatal("lost the previous chapters", err)
	}
	if w := post("action=reanalyze"); w.Code != 409 {
		t.Fatal("accepted a second reanalysis from a stale page", w.Code)
	}
}
