package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestArchivePipeline(t *testing.T) {
	entries := []wikiEntry{{Key: "one"}, {Key: "two"}, {Key: "three"}, {Key: "four"}}
	failure := errors.New("stage failed")
	for _, tc := range []struct {
		name, failedKey string
		completed       int
	}{
		{"success", "", 4},
		{"download", "three", 2},
		{"transcribe", "two", 1},
		{"publish", "one", 0},
		{"interrupt", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			// The first publication cannot proceed until all three workers
			// are active. A failure must release every blocked sender.
			fetchingThird := make(chan struct{})
			transcribingSecond := make(chan struct{})
			release := make(chan struct{})
			var downloaded, analyzed, completed []wikiEntry
			fetch := func(ctx context.Context, a *archiveTask) error {
				downloaded = append(downloaded, a.entry)
				if a.entry.Key == "three" {
					close(fetchingThird)
					if tc.name == "transcribe" {
						// The ASR failure must cancel a download still in progress.
						<-ctx.Done()
						return ctx.Err()
					}
					select {
					case <-release:
					case <-ctx.Done():
						return ctx.Err()
					}
					if tc.name == "download" {
						return failure
					}
				}
				return nil
			}
			transcribe := func(ctx context.Context, a *archiveTask) error {
				analyzed = append(analyzed, a.entry)
				if a.entry.Key == "two" {
					close(transcribingSecond)
					select {
					case <-release:
					case <-ctx.Done():
						return ctx.Err()
					}
					if tc.name == "transcribe" {
						return failure
					}
				}
				return nil
			}
			publish := func(ctx context.Context, a *archiveTask) error {
				if a.entry.Key == "one" {
					for _, started := range []chan struct{}{fetchingThird, transcribingSecond} {
						select {
						case <-started:
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					switch tc.name {
					case "interrupt":
						cancel()
						return ctx.Err()
					case "publish":
						return failure
					}
					close(release)
				}
				completed = append(completed, a.entry)
				return nil
			}
			err := runArchivePipeline(ctx, entries, fetch, transcribe, publish)
			switch tc.name {
			case "success":
				if err != nil || !slices.Equal(downloaded, entries) || !slices.Equal(analyzed, entries) {
					t.Fatal(downloaded, analyzed, err)
				}
			case "interrupt":
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			default:
				if !errors.Is(err, failure) || !strings.HasPrefix(err.Error(), tc.failedKey+" ") {
					t.Fatalf("lost original failure: %v", err)
				}
			}
			if !slices.Equal(completed, entries[:tc.completed]) {
				t.Fatalf("unexpected publications: %v", completed)
			}
			if tc.completed < 4 && (len(downloaded) != 3 || len(analyzed) != 2) {
				t.Fatal("ran too far ahead", downloaded, analyzed)
			}
		})
	}
}

func TestArchiveDownloadsAheadOfTranscription(t *testing.T) {
	setupArchiveDownloader(t, `#!/usr/bin/env bash
set -eu
url=${!#}
id=${url##*=}
while [[ $1 != -P ]]; do shift; done
printf %s "$id" > "$2/$id.mka"
`)
	if err := os.WriteFile("ffprobe", []byte("#!/usr/bin/env bash\necho audio\n"), 0700); err != nil {
		t.Fatal(err)
	}
	l, err := openLibrary(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	entries := []wikiEntry{
		{Key: "ep:001:part:01", Episode: 1, Title: "配信", YouTube: "aaaa1111111"},
		{Key: "ep:001:part:02", Episode: 1, Title: "配信", YouTube: "bbbb2222222"},
		{Key: "ep:002", Episode: 2, Title: "配信", YouTube: "cccc3333333"},
		{Key: "ep:003", Episode: 3, Title: "配信", YouTube: "dddd4444444"},
	}
	b := archiveBatch{l, archiveOptions{out: t.TempDir(), entries: entries}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	allFetched := make(chan struct{})
	var fetched, published []wikiEntry
	fetch := func(ctx context.Context, a *archiveTask) error {
		if err := b.fetch(ctx, a); err != nil {
			return err
		}
		fetched = append(fetched, a.entry)
		if len(fetched) == len(entries) {
			close(allFetched)
		}
		return nil
	}
	transcribe := func(ctx context.Context, a *archiveTask) error {
		// The first transcript stays busy until the last file is on disk.
		select {
		case <-allFetched:
		case <-ctx.Done():
			return ctx.Err()
		}
		audio, err := os.ReadFile(a.media.Path)
		if err != nil {
			return err
		}
		if string(audio) != a.entry.YouTube {
			return fmt.Errorf("wrong audio for %s: %s", a.entry.Key, audio)
		}
		return nil
	}
	publish := func(_ context.Context, a *archiveTask) error {
		published = append(published, a.entry)
		return nil
	}
	if err := runArchivePipeline(ctx, entries, fetch, transcribe, publish); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fetched, entries) || !slices.Equal(published, entries) {
		t.Fatal("wrong processing order", fetched, published)
	}
}

func TestWikiPipelineIsolation(t *testing.T) {
	l, err := openLibrary(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	entries := []wikiEntry{
		{Key: "ep:001:part:01", Episode: 1, Title: "配信", YouTube: "aaaa1111111"},
		{Key: "ep:001:part:02", Episode: 1, Title: "配信", YouTube: "bbbb2222222"},
		{Key: "ep:002", Episode: 2, Title: "配信", YouTube: "cccc3333333"},
	}
	t.Setenv("OPENAI_API_KEY", "test")
	opts := archiveOptions{out: t.TempDir(), entries: entries}
	legacy := filepath.Join(l.Source, "配信 #1.mp4")
	if err := os.WriteFile(legacy, []byte("unknown"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := l.processArchives(t.Context(), entries, opts); err == nil || !strings.Contains(err.Error(), "動画を特定できません") {
		t.Fatalf("accepted ambiguous legacy video: %v", err)
	}
	for i, e := range entries {
		path := filepath.Join(l.Source, archiveFilename(e))
		if err := os.WriteFile(path, []byte(e.YouTube), 0600); err != nil {
			t.Fatal(err)
		}
		r, err := l.archiveRecording(e, true)
		if err != nil || r.Path != path {
			t.Fatal(r, err)
		}
		tr := transcript{Version: 1, ID: e.YouTube, EmbeddingModel: embeddingModel, Complete: true,
			Source: source{Path: path, Bytes: r.Bytes, Modified: r.Modified},
			Words:  []word{{span{100, 900, nil}, "発話" + e.YouTube}}}
		if err := saveJSON(filepath.Join(r.Work, "transcript.json"), tr); err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			book := chapterCatalog{Format: chapterFormat, TranscriptID: tr.ID, Complete: true, Source: tr.Source}
			q := topicQuote{timeRange{100, 900}, "話者", "章" + e.YouTube}
			book.Chapters = []chapter{{Topics: []topic{{Evidence: []topicQuote{q}}}}}
			if err := saveJSON(filepath.Join(r.Work, "chapters.json"), book); err != nil {
				t.Fatal(err)
			}
		}
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Input string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		i := (int(calls.Add(1)) - 1) % len(entries)
		for j, e := range entries {
			if strings.Contains(req.Input, e.YouTube) != (i == j) {
				t.Errorf("wrong material for %s: %s", entries[i].Key, req.Input)
			}
		}
		payload := fmt.Sprintf(`{"events":[{"text":"出来事%s","check":"","refs":[1]}]}`, entries[i].YouTube)
		fmt.Fprintf(w, `{"status":"completed","usage":{"input_tokens":3,"output_tokens":2},"output":[{"type":"message","content":[{"type":"output_text","text":%q}]}]}`, payload)
	}))
	defer server.Close()
	l.endpoint = server.URL
	serial := archiveOptions{out: t.TempDir(), entries: entries, serial: true}
	for _, mode := range []archiveOptions{opts, serial} {
		if err := l.processArchives(t.Context(), entries, mode); err != nil {
			t.Fatal(err)
		}
	}
	for i, e := range entries {
		base := wikiArchiveBase(e.Key)
		for _, suffix := range []string{".json", "-review.md", "-all.md"} {
			path := base + suffix
			got, err := os.ReadFile(filepath.Join(opts.out, path))
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile(filepath.Join(serial.out, path))
			if err != nil || !bytes.Equal(got, want) || !bytes.Contains(got, []byte("出来事"+e.YouTube)) {
				t.Fatalf("wrong output %s: %v\n%s", path, err, got)
			}
		}
		b, err := readWikiCatalog(filepath.Join(opts.out, base+".json"))
		if err != nil || b.Entry != e || filepath.Base(b.Source.Path) != archiveFilename(e) || (b.Route == "chapters") != (i == 1) {
			t.Fatal(b, err)
		}
	}
	t.Setenv("OPENAI_API_KEY", "")
	if err := l.processArchives(t.Context(), entries, opts); err != nil || calls.Load() != 6 {
		t.Fatal("unexpected API calls on resume", calls.Load(), err)
	}

	// Simulate replacing the transcript while it is queued for the API.
	// Even the episode number and YouTube ID still agree in this case.
	t.Setenv("OPENAI_API_KEY", "test")
	batch := archiveBatch{l, archiveOptions{out: t.TempDir(), entries: entries}}
	task := archiveTask{entry: entries[0]}
	if err := task.run(t.Context(), batch.fetch, batch.transcribe); err != nil {
		t.Fatal(err)
	}
	tr, err := loadTranscript(task.input)
	if err != nil {
		t.Fatal(err)
	}
	tr.Source.Modified++
	if err := saveJSON(task.input, tr); err != nil {
		t.Fatal(err)
	}
	if err := batch.publish(t.Context(), &task); err == nil || !strings.Contains(err.Error(), "一致しません") || calls.Load() != 6 {
		t.Fatalf("submitted a replaced transcript: %v, calls %d", err, calls.Load())
	}
	if _, err := os.Stat(task.events); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected checkpoint: %v", err)
	}
}
