package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

const wikiAudioDir = "wiki-audio"

type archiveOptions struct {
	out       string // Non-empty when extracting Wiki events.
	entries   []wikiEntry
	names     *wikiNameIndex
	audioOnly bool
	dry       bool
	serial    bool
}

func archiveCommand(ctx context.Context, f *flag.FlagSet, args []string, data, src *string) error {
	var opts archiveOptions
	var namePath string
	state := f.String("state", "cielolivt-streams.json", "stream ledger")
	f.BoolVar(&opts.dry, "dry-run", false, "show planned downloads and reuse without processing")
	if f.Name() == "wiki" {
		f.BoolVar(&opts.serial, "serial", false, "finish each recording before starting the next")
		f.StringVar(&opts.out, "out", "", "directory for Wiki candidates and reviews (default DATA/wiki)")
		f.StringVar(&namePath, "names", "", "character dictionary (default DATA/wiki-names.tsv if available)")
	} else {
		f.BoolVar(&opts.audioOnly, "audio-only", false, "download only Wiki audio for missing recordings")
	}
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() == 0 {
		if f.Name() == "wiki" {
			return errors.New("usage: library wiki [-serial] [-dry-run] 8 9-12 ep:125:part:02")
		}
		return errors.New("usage: library download [-audio-only] [-dry-run] 8 9-12 ep:125:part:02")
	}
	l, err := openLibrary(*data, *src)
	if err != nil {
		return err
	}
	if f.Name() == "wiki" && opts.out == "" {
		opts.out = filepath.Join(l.Data, "wiki")
	}
	if f.Name() == "wiki" {
		opts.names, err = loadWikiNameIndex(l.Data, namePath)
		if err != nil {
			return err
		}
	}
	entries, err := wikiEntries(*state)
	if err != nil {
		return err
	}
	opts.entries = entries
	selected, err := selectArchives(entries, f.Args())
	if err != nil {
		return err
	}
	return l.processArchives(ctx, selected, opts)
}

var archiveKey = regexp.MustCompile(`^ep:[0-9]+(?:\.[0-9]+)?(:part:[0-9]+)?$`)
var archiveNumber = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?$`)
var youtubeID = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)

// Resolve the full request before downloading or making any paid API calls.
func selectArchives(entries []wikiEntry, selectors []string) ([]wikiEntry, error) {
	byKey := make(map[string]wikiEntry)
	byEpisode := make(map[float64][]string)
	for _, e := range entries {
		if _, ok := byKey[e.Key]; ok {
			return nil, fmt.Errorf("台帳にキーが重複しています: %q", e.Key)
		}
		byKey[e.Key] = e
		byEpisode[e.Episode] = append(byEpisode[e.Episode], e.Key)
	}
	numbers := slices.Sorted(maps.Keys(byEpisode))
	for _, parts := range byEpisode {
		slices.Sort(parts)
	}
	var keys []string
	for _, s := range selectors {
		if archiveKey.MatchString(s) {
			keys = append(keys, s)
			continue
		}
		first, last, interval := strings.Cut(strings.TrimPrefix(s, "#"), "-")
		if !interval && archiveNumber.MatchString(first) {
			n, err := strconv.ParseFloat(first, 64)
			if err != nil || n <= 0 || len(byEpisode[n]) == 0 {
				return nil, fmt.Errorf("台帳に第%s回がありません", first)
			}
			keys = append(keys, byEpisode[n]...)
			continue
		}
		start, err1 := strconv.Atoi(first)
		end, err2 := strconv.Atoi(last)
		if err1 != nil || err2 != nil || start <= 0 || end < start {
			return nil, fmt.Errorf("話数、範囲、台帳のキーを指定してください: %q", s)
		}
		for i := 0; i <= end-start; i++ {
			if len(byEpisode[float64(start+i)]) == 0 {
				return nil, fmt.Errorf("台帳に第%d回がありません", start+i)
			}
		}
		// Include interludes such as #171.5 only when inside the range.
		for _, n := range numbers {
			if float64(start) <= n && n <= float64(end) {
				keys = append(keys, byEpisode[n]...)
			}
		}
	}
	var selected []wikiEntry
	seen := map[string]string{}
	for _, key := range keys {
		e, ok := byKey[key]
		if !ok || !archiveKey.MatchString(key) || e.Episode <= 0 {
			return nil, fmt.Errorf("台帳で話数を確認できません: %q", key)
		}
		if !youtubeID.MatchString(e.YouTube) {
			return nil, fmt.Errorf("%s のYouTube動画IDが未登録または不正です。台帳を確認してください", e.Key)
		}
		if prev, ok := seen[e.YouTube]; ok {
			if prev != e.Key {
				fmt.Fprintf(os.Stderr, "%s は %s と同じ動画なので省略します (%s)\n", e.Key, prev, e.YouTube)
			}
			continue
		}
		seen[e.YouTube] = e.Key
		selected = append(selected, e)
	}
	return selected, nil
}

func downloadArchive(ctx context.Context, id, dest string) error {
	cmd := exec.CommandContext(ctx, "./download-youtube.sh", "--place", dest, "https://www.youtube.com/watch?v="+id)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	cmd.Env = slices.DeleteFunc(os.Environ(), func(s string) bool { return strings.HasPrefix(s, "OPENAI_API_KEY=") })
	// Interrupt the downloader and its ffmpeg child together with the shell.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("取得に失敗しました (%s): %w", dest, err)
	}
	return nil
}

func archiveFilename(e wikiEntry) string {
	title := strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, e.Title)
	// Leave room for the episode number and video ID on both Linux and Windows.
	runes := []rune(title)
	title = strings.TrimSpace(string(runes[:min(50, len(runes))]))
	if !episodeNumber.MatchString(title) {
		title = fmt.Sprintf("%s #%g", title, e.Episode)
	}
	return fmt.Sprintf("%s [%s].mp4", title, e.YouTube)
}

func (l *recordingLibrary) archiveRecording(e wikiEntry, audioOnly bool) (recording, error) {
	all, err := l.scanRecordings(audioOnly)
	if err != nil {
		return recording{}, err
	}
	var audio, byID, legacy []recording
	for _, r := range all {
		if strings.EqualFold(filepath.Ext(r.Path), ".mka") {
			if r.YouTube == e.YouTube {
				audio = append(audio, r)
			}
		} else if r.YouTube == e.YouTube {
			byID = append(byID, r)
		} else if r.YouTube == "" && r.Episode == fmt.Sprint(e.Episode) && r.Title == e.Title {
			legacy = append(legacy, r)
		}
	}
	// A later video download must not change the source of an ongoing Wiki run.
	if len(audio) > 0 {
		byID = audio
	} else if len(byID) == 0 {
		byID = legacy
	}
	switch len(byID) {
	case 0:
		if audioOnly {
			name := strings.TrimSuffix(archiveFilename(e), ".mp4") + ".mka"
			return recording{Path: filepath.Join(l.Source, wikiAudioDir, name)}, nil
		}
		return recording{Path: filepath.Join(l.Source, archiveFilename(e))}, nil
	case 1:
		if byID[0].Bytes == 0 {
			return recording{}, fmt.Errorf("空のファイルです: %s", byID[0].Path)
		}
		return byID[0], nil
	default:
		return recording{}, fmt.Errorf("候補が複数あります: %s, %s", byID[0].Path, byID[1].Path)
	}
}

func wikiArchiveBase(key string) string {
	return strings.ReplaceAll(strings.TrimPrefix(key, "ep:"), ":", "-")
}

type archiveBatch struct {
	*recordingLibrary
	archiveOptions
}

// Only the current stage owns the task. Hand the recording and its paths to
// the next stage together, never look them up again by episode number.
type archiveTask struct {
	entry  wikiEntry
	media  recording
	input  string
	events string
	cached *wikiCatalog
}

type archiveStage func(context.Context, *archiveTask) error

func (a *archiveTask) run(ctx context.Context, stages ...archiveStage) error {
	for _, stage := range stages {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := stage(ctx, a); err != nil {
			return fmt.Errorf("%s %s: %w", a.entry.Key, a.entry.Title, err)
		}
	}
	return nil
}

func (l *recordingLibrary) processArchives(ctx context.Context, selected []wikiEntry, opts archiveOptions) error {
	b := archiveBatch{l, opts}
	if b.out != "" && len(selected) > 1 && !b.dry && !b.serial {
		return runArchivePipeline(ctx, selected, b.fetch, b.transcribe, b.publish)
	}
	stages := []archiveStage{b.fetch}
	if b.out != "" {
		stages = append(stages, b.transcribe, b.publish)
	}
	for _, e := range selected {
		a := archiveTask{entry: e}
		if err := a.run(ctx, stages...); err != nil {
			return err
		}
	}
	return nil
}

// The downloader can finish the entire selection while ASR is busy. Only
// task metadata is queued here. The audio stays on disk. On failure cancel
// only upstream work and finish earlier recordings in request order.
func runArchivePipeline(ctx context.Context, entries []wikiEntry, fetch, transcribe, publish archiveStage) error {
	asrCtx, stopASR := context.WithCancel(ctx)
	fetchCtx, stopFetch := context.WithCancel(asrCtx)
	downloaded := make(chan *archiveTask, len(entries))
	ready := make(chan *archiveTask)
	var workers sync.WaitGroup
	var fetchErr, asrErr, wikiErr error
	workers.Go(func() {
		defer close(downloaded)
		for _, e := range entries {
			a := &archiveTask{entry: e}
			if fetchErr = a.run(fetchCtx, fetch); fetchErr != nil {
				return
			}
			downloaded <- a
		}
	})
	workers.Go(func() {
		defer close(ready)
		defer stopFetch()
		for a := range downloaded {
			if asrErr = a.run(asrCtx, transcribe); asrErr != nil {
				return
			}
			select {
			case ready <- a:
			case <-asrCtx.Done():
				return
			}
		}
	})
	for a := range ready {
		if wikiErr = a.run(ctx, publish); wikiErr != nil {
			break
		}
	}
	stopASR()
	workers.Wait()
	// A downstream error may have interrupted a later download or ASR job.
	return cmp.Or(ctx.Err(), wikiErr, asrErr, fetchErr)
}

func (a *archiveTask) catalog() (wikiCatalog, error) {
	b, err := readWikiCatalog(a.events)
	if err != nil {
		return b, err
	}
	if b.Format != wikiFormat || b.Entry.Key != a.entry.Key || b.Entry.YouTube != a.entry.YouTube ||
		(a.media.ID != "" && !a.media.fullSource(b.Source)) {
		return b, fmt.Errorf("台帳と保存済みの動画が一致しません。別の -out を指定してください: %s", a.events)
	}
	if err := a.entry.checkWikiMedia(b.Source.Path); err != nil {
		return b, err
	}
	return b, nil
}

func (b archiveBatch) fetch(ctx context.Context, a *archiveTask) error {
	e := a.entry
	if b.out != "" {
		a.events = filepath.Join(b.out, wikiArchiveBase(e.Key)+".json")
		saved, err := a.catalog()
		if err == nil {
			if saved.Complete {
				a.cached = &saved
				return nil
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if !b.dry && strings.TrimSpace(os.Getenv("OPENAI_API_KEY")) == "" {
			return errors.New("Wiki抽出には OPENAI_API_KEY が必要です。音声取得のみなら library download -audio-only を使えます")
		}
	}

	audioOnly := b.out != "" || b.audioOnly
	r, err := b.archiveRecording(e, audioOnly)
	if err != nil {
		return err
	}
	if r.ID == "" {
		action := "動画を取得"
		if audioOnly {
			action = "音声のみ取得"
		}
		fmt.Printf("%s\t%s\t%s\n", e.Key, action, r.Path)
		if !b.dry {
			dest := r.Path
			if err := downloadArchive(ctx, e.YouTube, dest); err != nil {
				return err
			}
			r, err = b.archiveRecording(e, audioOnly)
			if err != nil {
				return err
			}
			if r.ID == "" || r.Path != dest {
				return fmt.Errorf("取得したファイルを確認できません: %s", dest)
			}
		}
	} else {
		if r.YouTube == "" {
			for _, other := range b.entries {
				if other.Episode == e.Episode && other.Title == e.Title && other.YouTube != e.YouTube {
					return fmt.Errorf("同じ話数・タイトルの配信が複数あり、動画を特定できません。ファイル名末尾に [YouTube ID] を付けてください: %s", r.Path)
				}
			}
		}
		fmt.Printf("%s\t再利用\t%s\n", e.Key, r.Path)
	}
	a.media = r
	return nil
}

func (b archiveBatch) transcribe(ctx context.Context, a *archiveTask) error {
	if a.cached != nil {
		return nil
	}
	e, r := a.entry, a.media
	if err := e.checkWikiMedia(r.Path); err != nil {
		return err
	}
	if r.Issue != "" {
		return errors.New(r.Issue)
	}
	a.input = filepath.Join(r.analysisDir(), "transcript.json")
	switch {
	case r.Chapters.Complete:
		a.input = filepath.Join(r.output(), "chapters.json")
		fmt.Printf("%s\t章を再利用\n", e.Key)
	case r.Transcript.Complete:
		fmt.Printf("%s\t文字起こしを再利用\n", e.Key)
	default:
		fmt.Printf("%s\t文字起こし・話者分離（ローカル）\n", e.Key)
		if !b.dry {
			do, err := b.prepareJob(ctx, r, "transcribe", nil)
			if err != nil {
				return err
			}
			return do()
		}
	}
	return nil
}

func (b archiveBatch) publish(ctx context.Context, a *archiveTask) error {
	if a.cached != nil {
		fmt.Printf("%s\t抽出済み\t%s\n", a.entry.Key, a.events)
		return saveWikiReviews(b.out, *a.cached, b.dry)
	}
	fmt.Printf("%s\tWiki候補を抽出（OpenAI API）\t%s\n", a.entry.Key, a.events)
	if b.dry {
		return nil
	}
	input := wikiInput{path: a.input, voices: b.Voices, media: &a.media}
	if err := extractWikiEvents(ctx, a.entry, input, a.events, b.endpoint, b.entries, b.names); err != nil {
		return err
	}
	saved, err := a.catalog()
	if err != nil {
		return err
	}
	return saveWikiReviews(b.out, saved, false)
}

func saveWikiReviews(out string, b wikiCatalog, dry bool) error {
	base := filepath.Join(out, wikiArchiveBase(b.Entry.Key))
	fmt.Printf("%s\t根拠発話\t%s-all.md\n%s\t採用チェック\t%s-review.md\n", b.Entry.Key, base, b.Entry.Key, base)
	if dry {
		return nil
	}
	if err := saveWikiReview(base+"-all.md", b, "review"); err != nil {
		return err
	}
	return saveWikiReview(base+"-review.md", b, "checklist")
}

// Reviewers can write their decisions directly in the Markdown. Never replace it.
func saveWikiReview(path string, b wikiCatalog, format string) error {
	var buf bytes.Buffer
	if err := writeWikiExport(&buf, b, format, ""); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = buf.WriteTo(f)
	return errors.Join(err, f.Close())
}
