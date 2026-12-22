package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const catalogFormat = "cieloli.topics.v1"

type timeRange struct {
	Start int64 `json:"start_ms"`
	End   int64 `json:"end_ms"`
}

type topicQuote struct {
	timeRange
	Speaker string `json:"speaker"`
	Text    string `json:"text"`
}

type topic struct {
	ID string `json:"id"`
	timeRange
	Title    string       `json:"title"`
	Summary  string       `json:"summary"`
	Evidence []topicQuote `json:"evidence"`
}

type catalog struct {
	Format         string      `json:"format"`
	TranscriptID   string      `json:"transcript_id"`
	TranscriptPath string      `json:"transcript_path"`
	Source         source      `json:"source"`
	Model          string      `json:"model"`
	Provider       string      `json:"provider,omitempty"`
	BatchCues      int         `json:"batch_cues,omitempty"` // Zero denotes the original 180-cue setting.
	Effort         string      `json:"reasoning_effort"`
	Fingerprint    string      `json:"input_sha256"`
	Next           int         `json:"processed_cues"`
	Complete       bool        `json:"complete"`
	Topics         []topic     `json:"topics"`
	Gaps           []timeRange `json:"transcript_gaps"`
	Usage          []apiUsage  `json:"api_usage"`
}

func topicsCommand(ctx context.Context, f *flag.FlagSet, args []string, endpoint string) error {
	out := f.String("out", "", "topic catalog JSON to create or resume")
	model := f.String("model", defaultTopicModel, "topic model")
	localURL := f.String("local-url", "", "local chat completions endpoint (e.g. Ollama)")
	batchCues := f.Int("batch-cues", 180, "maximum number of subtitle cues per request")
	effort := f.String("effort", defaultTopicEffort, "reasoning effort for this model")
	voices := f.String("voices", ".cieloli/voices", "local speaker label directory")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 1 || *out == "" || *model == "" || *effort == "" {
		return errors.New("usage: topics -out TOPICS.json [-model MODEL] [-effort EFFORT] TRANSCRIPT.json")
	}
	if *batchCues <= 0 {
		return errors.New("-batch-cues must be positive")
	}
	opt := topicOptions{Out: *out, Voices: *voices, LocalURL: *localURL, Batch: *batchCues}
	f.Visit(func(flag *flag.Flag) {
		switch flag.Name {
		case "model":
			opt.Model = *model
		case "effort":
			opt.Effort = *effort
		}
	})
	result, err := generateTopics(ctx, endpoint, f.Arg(0), opt)
	if err != nil {
		return err
	}
	printUsage(result.Model, result.Provider, result.Usage)
	printCatalog(*result)
	return nil
}

type topicOptions struct {
	Out, Voices, LocalURL, Model, Effort string
	Batch                                int
	Names                                map[string]identity
}

func generateTopics(ctx context.Context, endpoint, input string, opt topicOptions) (*catalog, error) {
	model, effort := opt.Model, opt.Effort
	if model == "" {
		model = defaultTopicModel
	}
	if effort == "" {
		effort = defaultTopicEffort
	}
	checkpointBatch := opt.Batch
	if checkpointBatch == 180 {
		checkpointBatch = 0
	}
	provider := ""
	if opt.LocalURL != "" {
		provider = "local"
	}
	transcriptPath, err := filepath.Abs(input)
	if err != nil {
		return nil, err
	}
	t, err := loadTranscript(transcriptPath)
	if err != nil {
		return nil, err
	}
	if !t.Complete {
		return nil, errors.New("transcript is incomplete; resume analyze first")
	}
	names := opt.Names
	if names == nil {
		names, err = resolveNames(t, opt.Voices)
	}
	if err != nil {
		return nil, err
	}
	var lines []topicQuote
	gaps := []timeRange{}
	cursor := t.Source.Start
	for _, c := range cues(t) {
		if c.Start-cursor >= 60000 {
			gaps = append(gaps, timeRange{cursor, c.Start})
		}
		cursor = max(cursor, c.End)
		lines = append(lines, topicQuote{timeRange{c.Start, c.End}, who(c.Speakers, names), c.Text})
	}
	if end := t.Source.Start + t.Processed; end-cursor >= 60000 {
		gaps = append(gaps, timeRange{cursor, end})
	}
	hash := sha256.New()
	if err := json.NewEncoder(hash).Encode(lines); err != nil {
		return nil, err
	}
	digest := fmt.Sprintf("%x", hash.Sum(nil))
	lock, err := lockOutput(opt.Out)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	var result catalog
	if data, err := os.ReadFile(opt.Out); errors.Is(err, os.ErrNotExist) {
		result = catalog{
			Format: catalogFormat, TranscriptID: t.ID, Source: t.Source,
			Model: model, Provider: provider, BatchCues: checkpointBatch, Effort: effort, Fingerprint: digest,
			Topics: []topic{}, Gaps: gaps, Usage: []apiUsage{},
		}
	} else if err != nil {
		return nil, err
	} else if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	} else {
		// Continue checkpoints made before the defaults changed with their original model.
		if result.Format != catalogFormat || result.TranscriptID != t.ID || result.Source != t.Source || result.Fingerprint != digest || result.Provider != provider || result.BatchCues != checkpointBatch ||
			result.Model == "" || result.Effort == "" || (opt.Model != "" && result.Model != model) || (opt.Effort != "" && result.Effort != effort) {
			return nil, fmt.Errorf("%s belongs to different input or topic settings; use another -out", opt.Out)
		}
	}
	if result.Next < 0 || result.Next > len(lines) || (result.Complete && result.Next != len(lines)) {
		return nil, errors.New("invalid topic checkpoint")
	}
	pathChanged := result.TranscriptPath != transcriptPath
	result.TranscriptPath = transcriptPath
	var key string
	if provider != "local" {
		key = strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
	}
	for start := result.Next; start < len(lines); {
		if provider != "local" && key == "" {
			return nil, errors.New("set OPENAI_API_KEY in the environment to generate topics")
		}
		end := start + 1
		for end < len(lines) && end-start < opt.Batch && lines[end].Start-lines[start].Start < 15*60000 {
			end++
		}
		var input strings.Builder
		var prev *topic
		if n := len(result.Topics); n > 0 && lines[start].Start-result.Topics[n-1].End < 60000 {
			prev = &result.Topics[n-1]
			fmt.Fprintf(&input, "直前の話題: %s — %s\n", prev.Title, prev.Summary)
		}
		fmt.Fprintln(&input, "今回の発言（番号 / 元動画の開始–終了 / 話者 / 台詞）")
		for i := start; i < end; i++ {
			line := lines[i]
			fmt.Fprintf(&input, "%d %s–%s %s %s\n", i+1, clockTime(line.Start), clockTime(line.End), line.Speaker, line.Text)
		}
		fmt.Fprintf(os.Stderr, "summarizing %s – %s (%d/%d cues)\n", clockTime(lines[start].Start), clockTime(lines[end-1].End), end, len(lines))
		var answer topicAnswer
		var usage *apiUsage
		prompt := input.String()
		if provider == "local" {
			prompt += fmt.Sprintf("\n今回の範囲は発言番号 %d〜%d。最初の first は %d。", start+1, end, start+1)
			if prev == nil {
				prompt += "直前の話題はないので continues_previous は false。"
			}
		}
		for attempt := 0; ; attempt++ {
			if provider == "local" {
				answer, usage, err = requestLocalTopics(ctx, opt.LocalURL, result.Model, result.Effort, prompt)
			} else {
				answer, usage, err = requestTopics(ctx, endpoint, key, result.Model, result.Effort, prompt)
			}
			if usage != nil {
				result.Usage = append(result.Usage, *usage)
			}
			if err == nil {
				err = appendTopics(&result, lines, start, end, answer, prev != nil)
			}
			if err == nil {
				break
			}
			if usage != nil {
				if saveErr := saveJSON(opt.Out, &result); saveErr != nil {
					return nil, errors.Join(err, saveErr)
				}
			}
			if provider != "local" || usage == nil || attempt >= 1 {
				return nil, err
			}
			fmt.Fprintf(os.Stderr, "retrying local batch: %v\n", err)
			prompt += fmt.Sprintf("\n前回は出力の検証に失敗しました (%v)。要約は短くまとめ、各 evidence をその話題の first 以上、次の first 未満にしてください。", err)
		}
		result.Next = end
		result.Complete = end == len(lines)
		if err := saveJSON(opt.Out, &result); err != nil {
			return nil, err
		}
		pathChanged = false
		start = end
	}
	if !result.Complete || pathChanged { // Also handles a silent or relocated transcript without another API request.
		result.Complete = true
		if err := saveJSON(opt.Out, &result); err != nil {
			return nil, err
		}
	}
	return &result, nil
}

// Cue numbers come from the request; timestamps, quotes and IDs are assigned locally.
func appendTopics(result *catalog, lines []topicQuote, start, end int, answer topicAnswer, hasPrevious bool) error {
	parts := answer.Topics
	if len(parts) == 0 || parts[0].First != start+1 || (answer.ContinuesPrevious && !hasPrevious) {
		return errors.New("invalid first topic or continuation in model response")
	}
	// Validate the entire response before advancing or changing a saved topic.
	batch := make([]topic, len(parts))
	for i, p := range parts {
		last := end
		if i+1 < len(parts) {
			last = parts[i+1].First - 1
		}
		if p.First < start+1 || p.First > last || last > end || p.Evidence < p.First || p.Evidence > last || strings.TrimSpace(p.Title) == "" || strings.TrimSpace(p.Summary) == "" {
			return fmt.Errorf("invalid topic at cue %d (evidence %d, last cue %d, batch %d–%d)", p.First, p.Evidence, last, start+1, end)
		}
		batch[i] = topic{
			timeRange: timeRange{lines[p.First-1].Start, lines[last-1].End},
			Title:     strings.TrimSpace(p.Title), Summary: strings.TrimSpace(p.Summary),
			Evidence: []topicQuote{lines[p.Evidence-1]},
		}
	}
	if answer.ContinuesPrevious {
		prev := &result.Topics[len(result.Topics)-1]
		prev.End = batch[0].End
		prev.Title = batch[0].Title
		prev.Summary = batch[0].Summary
		prev.Evidence = append(prev.Evidence, batch[0].Evidence...)
		batch = batch[1:]
	}
	for _, item := range batch {
		item.ID = fmt.Sprintf("T%03d", len(result.Topics)+1)
		result.Topics = append(result.Topics, item)
	}
	return nil
}

func usageTotals(model string, usage []apiUsage) (input, cached, written, output, reasoning int64, usd float64, priced bool) {
	// USD per million tokens, Standard speed with 30-minute cache writes (2026-12-09).
	type rates struct{ input, cached, write, output float64 }
	price, priced := map[string]rates{
		"gpt-6.2-astra": {8, 0.40, 10, 40},
		"gpt-6.2-sol":   {2, 0.10, 2.50, 10},
	}[model]
	for _, u := range usage {
		input += u.Input
		cached += u.InputDetails.Cached
		written += u.InputDetails.Write
		output += u.Output
		reasoning += u.OutputDetails.Reasoning
		uncached := u.Input - u.InputDetails.Cached - u.InputDetails.Write
		inPrice := float64(uncached)*price.input + float64(u.InputDetails.Cached)*price.cached + float64(u.InputDetails.Write)*price.write
		outPrice := float64(u.Output) * price.output
		if u.Input > 272000 {
			inPrice *= 2
			outPrice *= 1.5
		}
		usd += (inPrice + outPrice) / 1e6
	}
	return
}

func printUsage(model, provider string, usage []apiUsage) {
	fmt.Fprintln(os.Stderr, usageSummary(model, provider, usage))
}

func usageSummary(model, provider string, usage []apiUsage) string {
	input, cached, written, output, reasoning, usd, priced := usageTotals(model, usage)
	if provider == "local" {
		return fmt.Sprintf("Local usage: input %d, output %d", input, output)
	}
	s := fmt.Sprintf("API usage: input %d (cached %d, writes %d), output %d (reasoning %d)", input, cached, written, output, reasoning)
	if priced {
		s += fmt.Sprintf(", estimated USD %.4f", usd)
	}
	return s
}

func printCatalog(c catalog) {
	if len(c.Topics) == 0 {
		fmt.Println("発話から抽出した話題はありません。")
	}
	for _, item := range c.Topics {
		fmt.Printf("%s  %s – %s  %s\n  %s\n", item.ID, clockTime(item.Start), clockTime(item.End), item.Title, item.Summary)
		for _, q := range item.Evidence {
			fmt.Printf("  %s  %s「%s」\n", clockTime(q.Start), q.Speaker, q.Text)
		}
	}
	for _, g := range c.Gaps {
		fmt.Printf("文字起こしの空白  %s – %s\n", clockTime(g.Start), clockTime(g.End))
	}
}
