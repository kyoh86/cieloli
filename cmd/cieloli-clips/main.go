// cieloli-clips prepares speaker-attributed transcripts of local recordings.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

const embeddingModel = "wespeaker_en_voxceleb_resnet34_LM"

type source struct {
	Path            string  `json:"path"`
	Bytes           int64   `json:"bytes"`
	Modified        int64   `json:"mtime_ns"`
	Start           int64   `json:"start_ms"`
	Duration        int64   `json:"limit_ms"`
	Language        string  `json:"language"`
	ClusterDistance float32 `json:"cluster_distance,omitempty"`
}

type speaker struct {
	ID     string    `json:"id"`
	Sample int64     `json:"sample_ms"`
	Vector []float32 `json:"embedding,omitempty"`
}

type span struct {
	Start    int64    `json:"start_ms"`
	End      int64    `json:"end_ms"`
	Speakers []string `json:"speakers,omitempty"`
}

type word struct {
	span
	Text string `json:"text"`
}

type transcript struct {
	Version        int       `json:"version"`
	ID             string    `json:"id"`
	Source         source    `json:"source"`
	EmbeddingModel string    `json:"embedding_model"`
	ASRModel       string    `json:"asr_model,omitempty"`
	Diarizer       string    `json:"diarization_model,omitempty"`
	Processed      int64     `json:"processed_ms"`
	Complete       bool      `json:"complete"`
	Speakers       []speaker `json:"speakers"`
	Turns          []span    `json:"activity"`
	Words          []word    `json:"words"`
	ASRMS          int64     `json:"asr_ms"`
	DiarizationMS  int64     `json:"diarization_ms"`
	ProcessingMS   int64     `json:"processing_ms"`
}

func saveJSON(path string, data any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".clips-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

// The lock file stays in place so concurrent writers always lock the same inode.
func lockOutput(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("cannot lock %s: %w", path, err)
	}
	return f, nil
}

func loadTranscript(path string) (transcript, error) {
	var t transcript
	data, err := os.ReadFile(path)
	if err != nil {
		return t, err
	}
	if err := json.Unmarshal(data, &t); err != nil {
		return t, err
	}
	if t.Version != 1 || t.ID == "" || t.EmbeddingModel != embeddingModel {
		return t, fmt.Errorf("unsupported transcript: %s", path)
	}
	if t.ASRModel == "" { // Older transcripts always used Nano.
		t.ASRModel = "nano"
	}
	if t.Diarizer == "" {
		t.Diarizer = sherpaModel
	}
	if t.Diarizer != sherpaModel && t.Diarizer != nemotronModel {
		return t, fmt.Errorf("unsupported diarization model %q", t.Diarizer)
	}
	if t.Diarizer == sherpaModel && t.Source.ClusterDistance == 0 { // Older sherpa files.
		t.Source.ClusterDistance = 0.5
	}
	// A saved embedding's sample time is the start of its first solo excerpt.
	// Keep the ID available for captions and review even if the audio evidence is missing.
	for i, s := range t.Speakers {
		if len(s.Vector) == 0 {
			continue
		}
		j := sort.Search(len(t.Turns), func(j int) bool { return t.Turns[j].End > s.Sample })
		if j < len(t.Turns) {
			turn := t.Turns[j]
			if turn.Start == s.Sample && len(turn.Speakers) == 1 && turn.Speakers[0] == s.ID && usableVoiceMS(turn.End-turn.Start) > 0 {
				continue
			}
		}
		t.Speakers[i].Vector = nil
	}
	return t, nil
}

func defaultRuntimeDir() string {
	runtimeDir := os.Getenv("CIELOLI_RUNTIME")
	if runtimeDir == "" {
		runtimeDir = ".cieloli/runtime"
	}
	if _, err := os.Stat(filepath.Join(runtimeDir, "cuda13", "crispasr", "libggml-cuda.so")); err == nil {
		runtimeDir = filepath.Join(runtimeDir, "cuda13")
	}
	return runtimeDir
}

func run(ctx context.Context, args []string) error {
	const usage = "usage: cieloli-clips {library|serve|analyze|speakers|label|label-review|match-speakers|show|clips|topics|chapters|wiki-names|wiki-events|wiki-export|pick|premiere} [options]"
	if len(args) == 0 {
		return errors.New(usage)
	}
	if args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Println(usage)
		return nil
	}
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	switch args[0] {
	case "library", "serve":
		return libraryCommand(ctx, args)
	case "topics":
		return topicsCommand(ctx, f, args[1:], responsesURL)
	case "chapters":
		return chaptersCommand(ctx, f, args[1:], responsesURL)
	case "wiki-names":
		return wikiNamesCommand(f, args[1:], os.Stdout)
	case "wiki-events":
		return wikiEventsCommand(ctx, f, args[1:], responsesURL)
	case "wiki-export":
		return wikiExportCommand(f, args[1:], os.Stdout)
	case "pick":
		return pickCommand(f, args[1:])
	case "premiere":
		return premiereCommand(ctx, f, args[1:])
	}
	store := f.String("voices", ".cieloli/voices", "local speaker label and reference directory")
	if args[0] == "analyze" {
		out := f.String("out", "", "output / resume JSON path (required)")
		start := f.Duration("start", 0, "start in the original recording, e.g. 1h2m")
		duration := f.Duration("duration", 0, "length to analyze, e.g. 10m (0: to end)")
		asrModel := f.String("asr-model", "auto", "auto, nano or 2b (auto prefers installed 2b on CUDA)")
		diarModel := f.String("diarizer", "auto", "auto, nemotron-3 (CUDA), or sherpa (CPU)")
		lang := f.String("lang", "ja", "Cohere language code")
		threads := f.Int("threads", 4, "CPU inference threads")
		distance := f.Float64("cluster-distance", 0, "sherpa clustering distance (0, 2], default 0.5")
		runtimeDir := defaultRuntimeDir()
		runtimeDirFlag := f.String("runtime", runtimeDir, "directory populated by setup-linux.sh")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if f.NArg() != 1 || *out == "" || *start < 0 || *duration < 0 || *start%time.Millisecond != 0 || *duration%time.Millisecond != 0 || *threads < 1 {
			return errors.New("usage: analyze -out RESULT.json [-start 1h] [-duration 10m] VIDEO")
		}
		distanceSet := false
		f.Visit(func(flag *flag.Flag) {
			if flag.Name == "cluster-distance" {
				distanceSet = true
			}
		})
		if distanceSet && (!(*distance > 0 && *distance <= 2) || float32(*distance) == 0) {
			return errors.New("-cluster-distance must be greater than 0 and at most 2")
		}
		return analyze(ctx, f.Arg(0), *out, *runtimeDirFlag, *store, *lang, *asrModel, *diarModel, start.Milliseconds(), duration.Milliseconds(), *threads, float32(*distance))
	}
	switch args[0] {
	case "match-speakers":
		apply := f.Bool("apply", false, "sync automatic labels with the current human voice references")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return errors.New("usage: match-speakers [-apply] [-voices DIR] RESULT.json")
		}
		t, err := loadTranscript(f.Arg(0))
		if err != nil {
			return err
		}
		return matchSpeakers(t, *store, *apply)
	case "label-review":
		port := f.Int("port", 8765, "local browser review port (0 selects a free port)")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if f.NArg() != 1 || *port < 0 || *port > 65535 {
			return errors.New("usage: label-review [-port PORT] [-voices DIR] RESULT.json")
		}
		return serveLabelReview(ctx, f.Arg(0), *store, *port)
	case "label":
		remember := f.Bool("remember", false, "use this voice as a reference for other recordings")
		mixed := f.Bool("mixed", false, "mark this ID as containing multiple people")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		name := strings.TrimSpace(f.Arg(2))
		if *mixed && (f.NArg() != 2 || *remember) || !*mixed && (f.NArg() != 3 || name == "") {
			return errors.New("usage: label [-remember] RESULT.json ID NAME | label -mixed RESULT.json ID")
		}
		t, err := loadTranscript(f.Arg(0))
		if err != nil {
			return err
		}
		return saveLabel(t, *store, f.Arg(1), labelState{Name: name, Mixed: *mixed}, *remember, nil)
	case "speakers", "show", "clips":
		format := "text"
		var groups bool
		if args[0] == "speakers" {
			f.BoolVar(&groups, "groups", false, "list unresolved IDs to listen to together")
		}
		if args[0] == "show" {
			f.StringVar(&format, "format", "text", "text or srt")
		}
		query := ""
		if args[0] == "show" || args[0] == "clips" {
			f.StringVar(&query, "query", "", "substring to find")
		}
		limit := 5
		videoID := ""
		model := ""
		if args[0] == "clips" {
			f.IntVar(&limit, "limit", 5, "maximum non-overlapping candidates")
			f.StringVar(&videoID, "youtube", "", "optional YouTube ID for playback links")
			f.StringVar(&model, "ollama", "", "ask this locally installed Ollama model to select scenes by content")
		}
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if f.NArg() != 1 || limit < 1 || (format != "srt" && format != "text") {
			return fmt.Errorf("usage: %s [options] RESULT.json", args[0])
		}
		t, err := loadTranscript(f.Arg(0))
		if err != nil {
			return err
		}
		if groups {
			voices, err := resolveVoices(t, *store)
			if err != nil {
				return err
			}
			for _, group := range speakerGroups(t, voices, reviewGroupSimilarity) {
				fmt.Println(strings.Join(group, "\t"))
			}
			return nil
		}
		names, err := resolveNames(t, *store)
		if err != nil {
			return err
		}
		switch args[0] {
		case "speakers":
			printSpeakers(t, names)
		case "show":
			return writeTranscript(os.Stdout, t, names, query, format)
		case "clips":
			cs := cues(t)
			var ranked []candidate
			if model == "" {
				ranked = candidates(cs, names, query)
			} else {
				ranked, err = selectScenes(ctx, "http://127.0.0.1:11434/api/chat", model, cs, names, query)
				if err != nil {
					return err
				}
			}
			printClips(cs, names, videoID, topCandidates(cs, ranked, limit))
		}
		return nil
	default:
		return fmt.Errorf("unknown command %q\n%s", args[0], usage)
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
