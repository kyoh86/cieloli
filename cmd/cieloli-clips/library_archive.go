package main

import (
	"bytes"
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
	"syscall"
)

const wikiAudioDir = "wiki-audio"

type archiveOptions struct {
	out       string // Non-empty when extracting Wiki events.
	entries   []wikiEntry
	names     *wikiNameIndex
	audioOnly bool
	dry       bool
}

func archiveCommand(ctx context.Context, f *flag.FlagSet, args []string, data, src *string) error {
	var opts archiveOptions
	var namePath string
	state := f.String("state", "cielolivt-streams.json", "stream ledger")
	f.BoolVar(&opts.dry, "dry-run", false, "show planned downloads and reuse without processing")
	if f.Name() == "wiki" {
		f.StringVar(&opts.out, "out", "", "directory for Wiki candidates and reviews (default DATA/wiki)")
		f.StringVar(&namePath, "names", "", "character dictionary (default DATA/wiki-names.tsv if available)")
	} else {
		f.BoolVar(&opts.audioOnly, "audio-only", false, "download only Wiki audio for missing recordings")
	}
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() == 0 {
		return fmt.Errorf("usage: library %s [-dry-run] 8 9-12 ep:125:part:02", f.Name())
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
	for _, e := range selected {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := l.processArchive(ctx, e, opts); err != nil {
			return fmt.Errorf("%s %s: %w", e.Key, e.Title, err)
		}
	}
	return nil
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

func (l *recordingLibrary) processArchive(ctx context.Context, e wikiEntry, opts archiveOptions) error {
	out, dry := opts.out, opts.dry
	var events string
	if out != "" {
		events = filepath.Join(out, wikiArchiveBase(e.Key)+".json")
		b, err := readWikiCatalog(events)
		if err == nil {
			if b.Format != wikiFormat || b.Entry.Key != e.Key || b.Entry.YouTube != e.YouTube {
				return fmt.Errorf("台帳と保存済みの動画が一致しません。別の -out を指定してください: %s", events)
			}
			if b.Complete {
				fmt.Printf("%s\t抽出済み\t%s\n", e.Key, events)
				return saveWikiReviews(out, b, dry)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if !dry && strings.TrimSpace(os.Getenv("OPENAI_API_KEY")) == "" {
			return errors.New("Wiki抽出には OPENAI_API_KEY が必要です。音声取得のみなら library download -audio-only を使えます")
		}
	}

	audioOnly := out != "" || opts.audioOnly
	r, err := l.archiveRecording(e, audioOnly)
	if err != nil {
		return err
	}
	if r.ID == "" {
		action := "動画を取得"
		if audioOnly {
			action = "音声のみ取得"
		}
		fmt.Printf("%s\t%s\t%s\n", e.Key, action, r.Path)
		if !dry {
			dest := r.Path
			if err := downloadArchive(ctx, e.YouTube, dest); err != nil {
				return err
			}
			r, err = l.archiveRecording(e, audioOnly)
			if err != nil {
				return err
			}
			if r.ID == "" || r.Path != dest {
				return fmt.Errorf("取得したファイルを確認できません: %s", dest)
			}
		}
	} else {
		fmt.Printf("%s\t再利用\t%s\n", e.Key, r.Path)
	}
	if out == "" {
		return nil
	}
	if r.Issue != "" {
		return errors.New(r.Issue)
	}
	input := filepath.Join(r.analysisDir(), "transcript.json")
	switch {
	case r.Chapters.Complete:
		input = filepath.Join(r.output(), "chapters.json")
		fmt.Printf("%s\t章を再利用\n", e.Key)
	case r.Transcript.Complete:
		fmt.Printf("%s\t文字起こしを再利用\n", e.Key)
	default:
		fmt.Printf("%s\t文字起こし・話者分離（ローカル）\n", e.Key)
		if !dry {
			do, err := l.prepareJob(ctx, r, "transcribe", nil)
			if err != nil {
				return err
			}
			if err := do(); err != nil {
				return err
			}
		}
	}
	fmt.Printf("%s\tWiki候補を抽出（OpenAI API）\t%s\n", e.Key, events)
	if dry {
		return nil
	}
	if err := extractWikiEvents(ctx, e, input, l.Voices, events, l.endpoint, opts.entries, opts.names); err != nil {
		return err
	}
	b, err := readWikiCatalog(events)
	if err != nil {
		return err
	}
	return saveWikiReviews(out, b, false)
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
