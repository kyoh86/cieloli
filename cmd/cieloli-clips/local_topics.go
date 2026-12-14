package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"
)

// The local chat endpoint uses the same schema, instructions, and cue numbers as Responses.
func requestLocalTopics(ctx context.Context, endpoint, model, effort, input string) (topicAnswer, *apiUsage, error) {
	var answer topicAnswer
	// Some models follow the schema while translating the requested catalog into English.
	input += "\nここまでが資料です。すべての見出しと要約は日本語で簡潔に書いてください。回答形式は {\"continues_previous\":false,\"topics\":[{\"first\":発言番号,\"evidence\":発言番号,\"title\":\"日本語の見出し\",\"summary\":\"日本語の要約\"}]} です。番号は資料の番号をそのまま使ってください。"
	data, err := json.Marshal(map[string]any{
		"model": model, "reasoning_effort": effort, "temperature": 0, "max_tokens": 8192,
		"messages": []map[string]string{{"role": "system", "content": topicInstructions}, {"role": "user", "content": input}},
		"response_format": map[string]any{"type": "json_schema", "json_schema": map[string]any{
			"name": "recording_topics", "strict": true, "schema": json.RawMessage(topicSchema),
		}},
	})
	if err != nil {
		return answer, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return answer, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 15 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return answer, nil, fmt.Errorf("local model: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 800))
		return answer, nil, fmt.Errorf("local model %s: %s", resp.Status, text)
	}
	var result struct {
		Choices []struct {
			Message struct{ Content string }
			Finish  string `json:"finish_reason"`
		}
		Usage *struct {
			Input  int64 `json:"prompt_tokens"`
			Output int64 `json:"completion_tokens"`
		}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&result); err != nil {
		return answer, nil, err
	}
	var usage *apiUsage
	if result.Usage != nil {
		usage = &apiUsage{Input: result.Usage.Input, Output: result.Usage.Output}
	}
	if len(result.Choices) == 0 {
		return answer, usage, fmt.Errorf("local model returned no choice")
	}
	choice := result.Choices[0]
	if choice.Finish != "stop" {
		return answer, usage, fmt.Errorf("local model stopped with %q", choice.Finish)
	}
	err = json.Unmarshal([]byte(choice.Message.Content), &answer)
	if err != nil {
		return answer, usage, err
	}
	for _, item := range answer.Topics {
		if strings.IndexFunc(item.Summary, func(r rune) bool { return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana) }) < 0 {
			return answer, usage, fmt.Errorf("local model returned a non-Japanese summary at cue %d", item.First)
		}
	}
	return answer, usage, nil
}
