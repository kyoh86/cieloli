package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTopicsResumeAndOfflineSelection(t *testing.T) {
	t.Run("standard", func(t *testing.T) {
		testTopicsResume(t, "gpt-6.2-sol", "medium", nil)
	})
	t.Run("previous defaults", func(t *testing.T) {
		testTopicsResume(t, "gpt-6.2-astra", "xhigh", []string{"-model", "gpt-6.2-astra", "-effort", "xhigh"})
	})
}

func testTopicsResume(t *testing.T, model, effort string, firstRunFlags []string) {
	dir := t.TempDir()
	input, out, picks := filepath.Join(dir, "transcript.json"), filepath.Join(dir, "topics.json"), filepath.Join(dir, "selection.json")
	const offset int64 = 5400000
	recording := transcript{Version: 1, ID: "recording", EmbeddingModel: embeddingModel, Source: source{Path: "/media/original.mp4", Start: offset, Language: "ja", ClusterDistance: 0.5}, Processed: 945000, Complete: true}
	for i, sec := range []int64{0, 850, 901, 935} {
		recording.Words = append(recording.Words, word{span{offset + sec*1000, offset + sec*1000 + 500, []string{"S01"}}, fmt.Sprintf("台詞%d", i+1)})
	}
	if err := saveJSON(input, recording); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_API_KEY", "test-key")
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var req struct {
			Model, Input string
			ServiceTier  string `json:"service_tier"`
			Reasoning    struct{ Effort string }
			Store        *bool
			Text         struct {
				Format struct {
					Type   string
					Strict bool
				}
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer test-key" || req.Model != model || req.Reasoning.Effort != effort || req.ServiceTier != "default" || req.Store == nil || *req.Store || req.Text.Format.Type != "json_schema" || !req.Text.Format.Strict || strings.Contains(req.Input, recording.Source.Path) {
			t.Errorf("wrong API request: %+v", req)
		}
		var answer string
		switch calls {
		case 1:
			if !strings.Contains(req.Input, "01:30:00.000") || strings.Contains(req.Input, "台詞3") {
				t.Errorf("first batch: %s", req.Input)
			}
			answer = `{"continues_previous":false,"topics":[{"first":1,"evidence":2,"title":"伝言","summary":"伝言を頼む"}]}`
		case 2:
			// Even a paid but invalid response must not damage a previous checkpoint.
			answer = `{"continues_previous":true,"topics":[{"first":3,"evidence":3,"title":"伝言","summary":"変更済み"},{"first":4,"evidence":5,"title":"別れ","summary":"範囲外"}]}`
		case 3:
			if !strings.Contains(req.Input, "直前の話題: 伝言") || strings.Contains(req.Input, "台詞1") {
				t.Errorf("resume: %s", req.Input)
			}
			answer = `{"continues_previous":true,"topics":[{"first":3,"evidence":3,"title":"伝言と返事","summary":"伝言を頼み、引き受ける"},{"first":4,"evidence":4,"title":"別れ","summary":"帰り道"}]}`
		default:
			t.Error("unexpected extra API call")
		}
		body := map[string]any{"status": "completed", "usage": map[string]any{"input_tokens": 50, "output_tokens": 15, "input_tokens_details": map[string]int{"cached_tokens": 10, "cache_write_tokens": 5}, "output_tokens_details": map[string]int{"reasoning_tokens": 8}}, "output": []any{map[string]any{"type": "reasoning"}, map[string]any{"type": "message", "content": []any{map[string]string{"type": "output_text", "text": answer}}}}}
		json.NewEncoder(w).Encode(body)
	}))
	defer server.Close()
	summarize := func(flags ...string) error {
		args := append([]string{"-voices", dir + "/voices", "-out", out}, flags...)
		return topicsCommand(context.Background(), flag.NewFlagSet("topics", flag.ContinueOnError), append(args, input), server.URL+"/v1/responses")
	}
	readResult := func() catalog {
		t.Helper()
		var c catalog
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	if err := summarize(firstRunFlags...); err == nil {
		t.Fatal("accepted out-of-range quote")
	}
	c := readResult()
	if c.Complete || c.Next != 2 || len(c.Topics) != 1 || c.Topics[0].Summary != "伝言を頼む" || len(c.Usage) != 2 {
		t.Fatal(c)
	}
	if err := run(context.Background(), []string{"pick", out}); err == nil {
		t.Fatal("selected unfinished catalog")
	}
	if err := summarize("-effort", "low"); err == nil || !strings.Contains(err.Error(), "different input or topic settings") {
		t.Fatalf("resumed with a different effort: %v", err)
	}
	if err := summarize(); err != nil {
		t.Fatal(err)
	}
	c = readResult()
	if !c.Complete || c.Next != 4 || len(c.Topics) != 2 || len(c.Gaps) != 1 || c.Gaps[0] != (timeRange{offset + 500, offset + 850000}) || len(c.Usage) != 3 || c.Usage[0].OutputDetails.Reasoning != 8 {
		t.Fatal(c)
	}
	a := c.Topics[0]
	if a.ID != "T001" || a.Start != offset || a.End != offset+901500 || a.Title != "伝言と返事" || len(a.Evidence) != 2 || a.Evidence[1].Text != "台詞3" {
		t.Fatal(a)
	}
	t.Setenv("OPENAI_API_KEY", "")
	if err := summarize(); err != nil || calls != 3 {
		t.Fatalf("reopened: calls=%d err=%v", calls, err)
	}
	pick := func(ids ...string) error {
		return run(context.Background(), append([]string{"pick", "-out", picks, out}, ids...))
	}
	if err := pick("T002", "T001"); err != nil {
		t.Fatal(err)
	}
	if err := pick("T003"); err == nil {
		t.Fatal("unknown topic accepted")
	}
	if err := pick("T001", "T001"); err == nil {
		t.Fatal("duplicate topic accepted")
	}
	var selected topicSelection
	data, err := os.ReadFile(picks)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &selected); err != nil || selected.Source != recording.Source || selected.TranscriptID != recording.ID || len(selected.Topics) != 2 || selected.Topics[0].ID != "T002" || selected.Topics[1].Evidence[0].Start != offset+850000 {
		t.Fatalf("picked %s, err %v", data, err)
	}
	recording.Words[0].Text = "訂正"
	if err := saveJSON(input, recording); err != nil {
		t.Fatal(err)
	}
	if err := summarize(); err == nil || !strings.Contains(err.Error(), "different input") {
		t.Fatalf("changed transcript: %v", err)
	}
}

func TestSilentTopicCatalog(t *testing.T) {
	dir := t.TempDir()
	input, out := filepath.Join(dir, "transcript.json"), filepath.Join(dir, "topics.json")
	r := transcript{Version: 1, ID: "silent", Source: source{Start: 70000}, Processed: 100000, Complete: true, EmbeddingModel: embeddingModel}
	if err := saveJSON(input, r); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_API_KEY", "")
	if err := run(context.Background(), []string{"topics", "-voices", dir + "/voices", "-out", out, input}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var c catalog
	if err := json.Unmarshal(data, &c); err != nil || !c.Complete || len(c.Topics) != 0 || len(c.Usage) != 0 || len(c.Gaps) != 1 || c.Gaps[0] != (timeRange{70000, 170000}) {
		t.Fatalf("%s %v", data, err)
	}
}

func TestLocalTopicsUsesChatSchemaWithoutCredentials(t *testing.T) {
	dir := t.TempDir()
	input, out := filepath.Join(dir, "transcript.json"), filepath.Join(dir, "topics.json")
	recording := transcript{Version: 1, ID: "local", Source: source{Language: "ja"}, Processed: 1000, Complete: true, EmbeddingModel: embeddingModel,
		Words: []word{{span{0, 500, []string{"S01"}}, "伝言して"}}}
	if err := saveJSON(input, recording); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_API_KEY", "must-not-be-forwarded")
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var req struct {
			Model    string
			Effort   string `json:"reasoning_effort"`
			Messages []struct{ Role, Content string }
			Format   struct{ Type string } `json:"response_format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if r.Header.Get("Authorization") != "" || req.Model != "gpt-oss:20b" || req.Effort != "medium" || req.Format.Type != "json_schema" ||
			len(req.Messages) != 2 || req.Messages[0].Content != topicInstructions || !strings.Contains(req.Messages[1].Content, "伝言して") {
			t.Errorf("unexpected local request: %+v", req)
		}
		content := `{"continues_previous":false,"topics":[{"first":1,"evidence":1,"title":"伝言","summary":"伝言を頼む。"}]}`
		if calls == 1 {
			content = strings.Replace(content, "伝言を頼む。", "They ask to pass on a message.", 1)
		} else if !strings.Contains(req.Messages[1].Content, "non-Japanese summary") {
			t.Error("local retry omitted the validation error")
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]string{"content": content}}}, "usage": map[string]int{"prompt_tokens": 123, "completion_tokens": 45}})
	}))
	defer server.Close()
	args := []string{"topics", "-out", out, "-voices", dir, "-model", "gpt-oss:20b", "-effort", "medium", input}
	if err := run(context.Background(), append([]string{"topics", "-local-url", server.URL}, args[1:]...)); err != nil {
		t.Fatal(err)
	}
	var result catalog
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &result); err != nil || !result.Complete || result.Provider != "local" || len(result.Usage) != 2 || result.Usage[0].Output != 45 || result.Usage[0].Input != 123 {
		t.Fatalf("unexpected local catalog: %s (%v)", data, err)
	}
	if err := run(context.Background(), args); err == nil || !strings.Contains(err.Error(), "different input or topic settings") {
		t.Fatalf("cloud endpoint accepted local checkpoint: %v", err)
	}
	if err := run(context.Background(), append([]string{"topics", "-local-url", server.URL, "-batch-cues", "45"}, args[1:]...)); err == nil || !strings.Contains(err.Error(), "different input or topic settings") {
		t.Fatalf("changed batch size accepted local checkpoint: %v", err)
	}
}
