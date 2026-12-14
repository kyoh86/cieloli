package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

const responsesURL = "https://api.openai.com/v1/responses"

var chapterIDPattern = regexp.MustCompile(`^C[0-9]+$`)
var exportDirPattern = regexp.MustCompile(`^premiere(?:-C[0-9]+)*$|^premiere-set-[a-f0-9]{20}$`)

type libraryEdition struct {
	Active          string `json:"active,omitempty"`
	Pending         string `json:"pending,omitempty"`
	Analysis        string `json:"analysis,omitempty"`
	PendingAnalysis string `json:"pending_analysis,omitempty"`
}

func readEdition(dir string) (libraryEdition, error) {
	var e libraryEdition
	b, err := os.ReadFile(filepath.Join(dir, "library-edition.json"))
	if errors.Is(err, os.ErrNotExist) {
		return e, nil
	}
	if err != nil {
		return e, err
	}
	if err = json.Unmarshal(b, &e); err != nil {
		return e, err
	}
	for _, id := range []string{e.Active, e.Pending, e.Analysis, e.PendingAnalysis} {
		if id != "" && (!filepath.IsLocal(id) || filepath.Base(id) != id || id == ".") {
			return e, errors.New("解析結果の保存先が不正です")
		}
	}
	if e.PendingAnalysis != "" && e.PendingAnalysis == e.Analysis {
		return e, errors.New("再解析の保存先が現在の解析と重複しています")
	}
	return e, nil
}

func editDirectory(ids []string) string {
	name := "premiere"
	if len(ids) > 0 {
		name += "-" + strings.Join(ids, "-")
	}
	if len(name) > 150 {
		sum := sha256.Sum256([]byte(name))
		return fmt.Sprintf("premiere-set-%x", sum[:10])
	}
	return name
}
func readBook(r recording) (chapterCatalog, error) {
	var b chapterCatalog
	data, err := os.ReadFile(filepath.Join(r.output(), "chapters.json"))
	if err != nil {
		return b, err
	}
	if err = json.Unmarshal(data, &b); err != nil {
		return b, err
	}
	if !b.Complete || b.Format != chapterFormat || b.TranscriptID != r.Transcript.ID || b.Source != r.Transcript.Source {
		return b, errors.New("この配信の章が完成していません")
	}
	return b, nil
}
func atomicDocument(path string, write func(io.Writer) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".library-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = write(f); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// Both front ends acquire the same on-disk lock before starting any background work.
func (l *recordingLibrary) prepareJob(ctx context.Context, r recording, action string, ids []string) (func() error, error) {
	switch action {
	case "run", "analyze", "transcribe", "export":
	case "proofread":
		if !r.Chapters.Complete {
			return nil, errors.New("章・目次作成を先に完了してください")
		}
	case "match", "topics", "retopic":
		if !r.Transcript.Complete {
			return nil, errors.New("文字起こし・話者分離を先に完了してください")
		}
	case "chapters":
		if !r.Topics.Complete {
			return nil, errors.New("トピック作成を先に完了してください")
		}
	case "reanalyze":
		if r.Transcript.ID == "" {
			return nil, errors.New("最初の解析を実行してください")
		}
	default:
		return nil, errors.New("操作が不明です")
	}
	if action == "export" || action == "proofread" {
		b, err := readBook(r)
		if err != nil {
			return nil, err
		}
		if len(b.Chapters) == 0 {
			return nil, errors.New("処理する章がありません")
		}
		seen := make(map[string]bool)
		for _, id := range ids {
			if !chapterIDPattern.MatchString(id) || seen[id] || !slices.ContainsFunc(b.Chapters, func(c chapter) bool { return c.ID == id }) {
				return nil, fmt.Errorf("章を選び直してください: %s", id)
			}
			seen[id] = true
		}
	}
	lock, err := lockOutput(filepath.Join(r.Work, "library-job"))
	if err != nil {
		return nil, err
	}
	edition, err := readEdition(r.Work)
	if err != nil || edition.Active != r.Edition.Active || edition.Analysis != r.Edition.Analysis {
		lock.Close()
		if err != nil {
			return nil, err
		}
		return nil, errors.New("解析結果が更新されました。配信を開き直してください")
	}
	r.Edition = edition
	jobFile := filepath.Join(r.Work, "library-job.json")
	jobAction := action
	if action == "export" && len(ids) > 0 {
		jobAction = "selection"
	}
	progress := func(stage string) error {
		return saveJSON(jobFile, libraryJob{Action: jobAction, Stage: stage, Running: true})
	}
	if err = progress("開始中"); err != nil {
		lock.Close()
		return nil, err
	}
	return func() error {
		defer lock.Close()
		stage := "開始中"
		update := func(next string) error { stage = next; return progress(next) }
		err := l.processRecording(ctx, r, action, ids, update)
		end := libraryJob{Action: jobAction, Stage: "完了"}
		if err != nil {
			end.Stage = stage
			end.Error = err.Error()
		}
		return errors.Join(err, saveJSON(jobFile, end))
	}, nil
}

func (l *recordingLibrary) processRecording(ctx context.Context, r recording, action string, ids []string, stage func(string) error) error {
	st, err := os.Stat(r.Path)
	if err != nil {
		return err
	}
	if st.Size() != r.Bytes || st.ModTime().UnixNano() != r.Modified {
		return errors.New("元動画が更新されました。一覧を再読み込みしてください")
	}
	previousID := r.Transcript.ID
	lang := r.Transcript.Source.Language
	if lang == "" {
		lang = "ja"
	}
	if action == "reanalyze" {
		old, err := loadTranscript(filepath.Join(r.analysisDir(), "transcript.json"))
		if err != nil {
			return err
		}
		if err := indexPreviousSamples(old, l.Voices); err != nil {
			return err
		}
		if r.Edition.PendingAnalysis == "" {
			r.Edition.PendingAnalysis = rand.Text()
			if err := saveJSON(filepath.Join(r.Work, "library-edition.json"), r.Edition); err != nil {
				return err
			}
		}
		// Only publish this generation once analysis, voice matching and SRT have finished.
		r.Edition = libraryEdition{Analysis: r.Edition.PendingAnalysis}
		r.Transcript, err = l.header(filepath.Join(r.analysisDir(), "transcript.json"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	transcriptPath := filepath.Join(r.analysisDir(), "transcript.json")
	if action == "retopic" {
		if r.Edition.Pending == "" {
			r.Edition.Pending = rand.Text()
			if err := saveJSON(filepath.Join(r.Work, "library-edition.json"), r.Edition); err != nil {
				return err
			}
		}
		r.Edition.Active = r.Edition.Pending
		r.Topics = resultHeader{}
	}
	topicPath := filepath.Join(r.output(), "topics.json")
	chapterPath := filepath.Join(r.output(), "chapters.json")
	proofread := func(book chapterCatalog) error {
		if err := stage("字幕校正"); err != nil {
			return err
		}
		t, err := loadTranscript(transcriptPath)
		if err != nil {
			return err
		}
		names, err := resolveNames(t, l.Voices)
		if err != nil {
			return err
		}
		return proofreadChapters(ctx, l.endpoint, r.output(), t, book, names, ids)
	}
	if action == "proofread" {
		book, err := readBook(r)
		if err != nil {
			return err
		}
		return proofread(book)
	}
	export := func() error {
		if err := stage("Premiere 書き出し"); err != nil {
			return err
		}
		return exportPremiere(ctx, chapterPath, transcriptPath, filepath.Join(r.output(), editDirectory(ids)), l.Voices, 10, ids)
	}
	if action == "export" {
		return export()
	}
	switch action {
	case "run", "analyze", "transcribe", "match", "reanalyze":
		if !r.Transcript.Complete {
			if err := stage("GPU順番待ち"); err != nil {
				return err
			}
			model, diar, distance := "2b", nemotronModel, float32(0)
			if r.Transcript.ID != "" {
				model, diar, lang, distance = "auto", "auto", r.Transcript.Source.Language, r.Transcript.Source.ClusterDistance
			}
			gpu, err := waitForGPU(ctx, l.Data)
			if err != nil {
				return err
			}
			err = stage("文字起こし・話者分離")
			if err == nil {
				err = analyze(ctx, r.Path, transcriptPath, defaultRuntimeDir(), l.Voices, lang, model, diar, 0, 0, 4, distance)
			}
			gpu.Close()
			if err != nil {
				return err
			}
		}
		if action == "transcribe" {
			return nil
		}
		t, err := loadTranscript(transcriptPath)
		if err != nil {
			return err
		}
		if action == "reanalyze" && (!t.Complete || t.ID == previousID || !r.fullSource(t.Source)) {
			return errors.New("再解析結果と元動画が一致しません")
		}
		if err := stage("話者照合"); err != nil {
			return err
		}
		if err := matchSpeakers(t, l.Voices, true); err != nil {
			return err
		}
		names, err := resolveNames(t, l.Voices)
		if err != nil {
			return err
		}
		if err := atomicDocument(filepath.Join(r.analysisDir(), "transcript.srt"), func(w io.Writer) error {
			return writeTranscript(w, t, names, "", "srt")
		}); err != nil {
			return err
		}
		if action == "analyze" || action == "match" {
			return nil
		}
		if action == "reanalyze" {
			if err := ctx.Err(); err != nil {
				return err
			}
			st, err := os.Stat(r.Path)
			if err != nil {
				return err
			}
			if st.Size() != r.Bytes || st.ModTime().UnixNano() != r.Modified {
				return errors.New("再解析中に元動画が更新されました")
			}
			return saveJSON(filepath.Join(r.Work, "library-edition.json"), r.Edition)
		}
	}
	if action != "chapters" {
		if err := l.recordingTopics(ctx, r, transcriptPath, topicPath, stage); err != nil {
			return err
		}
		if action == "topics" {
			return nil
		}
	}
	if err := stage("章作成"); err != nil {
		return err
	}
	var book *chapterCatalog
	if action != "retopic" && r.Chapters.Complete {
		saved, e := readBook(r)
		err = e
		book = &saved
	} else {
		book, err = generateChapters(ctx, l.endpoint, topicPath, chapterPath, defaultTopicModel, defaultTopicEffort)
	}
	if err != nil {
		return err
	}
	if err := atomicDocument(filepath.Join(r.output(), "chapters.html"), func(w io.Writer) error { return writeChapterHTML(w, book.Source, book.Chapters, book.Gaps) }); err != nil {
		return err
	}
	if action == "retopic" {
		r.Edition.Pending = ""
		return saveJSON(filepath.Join(r.Work, "library-edition.json"), r.Edition)
	}
	if action == "chapters" || len(book.Chapters) == 0 {
		return nil
	}
	if err := proofread(*book); err != nil {
		return err
	}
	return export()
}

func (l *recordingLibrary) recordingTopics(ctx context.Context, r recording, transcriptPath, topicPath string, stage func(string) error) error {
	// A saved topic summary belongs to the original cue/label snapshot. Later speaker
	// decisions affect subtitles without invalidating an already paid-for summary.
	if r.Topics.Complete {
		return nil
	}
	if err := stage("トピック作成"); err != nil {
		return err
	}
	path := filepath.Join(r.output(), "topic-speaker-names.json")
	var names map[string]identity
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		t, loadErr := loadTranscript(transcriptPath)
		if loadErr != nil {
			return loadErr
		}
		names, err = resolveNames(t, l.Voices)
		if err != nil {
			return err
		}
		err = saveJSON(path, names)
	case err == nil:
		err = json.Unmarshal(b, &names)
	}
	if err != nil {
		return err
	}
	_, err = generateTopics(ctx, l.endpoint, transcriptPath, topicOptions{Out: topicPath, Voices: l.Voices, Batch: 180, Names: names})
	return err
}

func waitForGPU(ctx context.Context, dir string) (*os.File, error) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		f, err := lockOutput(filepath.Join(dir, "library-gpu"))
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return f, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-tick.C:
		}
	}
}
