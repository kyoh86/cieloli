package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type recordingLibrary struct {
	Source, Data, Voices, endpoint string
	mu                             sync.Mutex
	headers                        map[string]cachedHeader
}

// Read only the index fields. Words and voice vectors stay on disk until an episode is opened.
type resultHeader struct {
	ID, Format, Model, Provider string
	Source                      source
	Complete                    bool
	Processed                   int64  `json:"processed_ms"`
	Next                        int    `json:"processed_cues"`
	TranscriptID                string `json:"transcript_id"`
	ASR                         string `json:"asr_model"`
	Diarizer                    string `json:"diarization_model"`
	Speakers, Topics, Chapters  []struct{}
	Usage                       []apiUsage `json:"api_usage"`
}
type cachedHeader struct {
	bytes    int64
	modified time.Time
	header   resultHeader
}

func (l *recordingLibrary) header(path string) (resultHeader, error) {
	st, err := os.Stat(path)
	if err != nil {
		return resultHeader{}, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	c, ok := l.headers[path]
	if ok && c.bytes == st.Size() && c.modified.Equal(st.ModTime()) {
		return c.header, nil
	}
	var h resultHeader
	f, err := os.Open(path)
	if err != nil {
		return h, err
	}
	defer f.Close()
	if err = json.NewDecoder(f).Decode(&h); err != nil {
		return h, fmt.Errorf("%s: %w", path, err)
	}
	l.headers[path] = cachedHeader{st.Size(), st.ModTime(), h}
	return h, nil
}

type recording struct {
	Issue                                            string
	Edition                                          libraryEdition
	ID, Title, Series, Episode, Relative, Path, Work string
	YouTube                                          string
	Bytes, Modified                                  int64
	Transcript, Topics, Chapters, Proof              resultHeader
	Job                                              libraryJob
	Reanalyzed                                       int64
}

const analysisVersions = ".cieloli-analyses"

func (r recording) fullSource(s source) bool {
	return s.Path == r.Path && s.Bytes == r.Bytes && s.Modified == r.Modified && s.Start == 0 && s.Duration == 0
}

func (r recording) analysisDir() string {
	if r.Edition.Analysis == "" {
		return r.Work
	}
	return filepath.Join(r.Work, analysisVersions, r.Edition.Analysis)
}

func (r recording) output() string {
	if r.Edition.Active == "" {
		return r.analysisDir()
	}
	return filepath.Join(r.analysisDir(), "editions", r.Edition.Active)
}
func (r recording) Base() string { return "/recordings/" + r.ID }
func (r recording) State() string {
	switch {
	case r.Job.Running:
		return "処理中"
	case r.Job.Error != "" || r.Issue != "":
		return "要確認"
	case r.Chapters.Complete:
		return "章作成済み"
	case r.Topics.Complete:
		return "トピック作成済み"
	case r.Transcript.Complete:
		return "文字起こし済み"
	case r.Transcript.ID != "":
		return "解析途中"
	default:
		return "未解析"
	}
}
func (r recording) Duration() string {
	if r.Transcript.Processed == 0 {
		return ""
	}
	return strings.Split(clockTime(r.Transcript.Processed), ".")[0]
}
func (r recording) Cost() string {
	var sum float64
	for _, h := range []resultHeader{r.Topics, r.Chapters, r.Proof} {
		if len(h.Usage) == 0 || h.Provider == "local" {
			continue
		}
		_, _, _, _, _, usd, priced := usageTotals(h.Model, h.Usage)
		if !priced {
			return "単価未登録"
		}
		sum += usd
	}
	return fmt.Sprintf("$%.4f", sum)
}
func (r recording) GB() string { return fmt.Sprintf("%.1f GB", float64(r.Bytes)/1e9) }

var episodeNumber = regexp.MustCompile(`(?i)(?:[#＃]\s*|第\s*|\bep\.?\s*)([0-9]+(?:\.[0-9]+)?)(?:\s*[話回])?`)
var seriesPrefix = regexp.MustCompile(`^【([^】]+)】\s*`)
var localEpisodePrefix = regexp.MustCompile(`^([0-9]+)-0_`)
var youtubeSuffix = regexp.MustCompile(`\s*\[([A-Za-z0-9_-]{11})\]$`)

func mediaID(path string, bytes, modified int64) string {
	if path == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%d", path, bytes, modified)))
	return fmt.Sprintf("%x", sum[:10])
}

func (l *recordingLibrary) recordings() ([]recording, error) {
	return l.scanRecordings(false)
}

// Keep Wiki audio out of the video player, Premiere exports and video selectors.
func (l *recordingLibrary) scanRecordings(includeWikiAudio bool) ([]recording, error) {
	var items []recording
	paths := map[string]int{}
	canonical := map[string]int{}
	err := filepath.WalkDir(l.Source, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			if path == l.Data || e.Name() == ".cieloli-downloads" {
				return filepath.SkipDir
			}
			return nil
		}
		switch strings.ToLower(filepath.Ext(path)) {
		case ".mp4", ".mkv", ".mov", ".webm", ".m4v", ".avi", ".mts", ".m2ts", ".ts", ".flv":
		case ".mka":
			if !includeWikiAudio || filepath.Dir(path) != filepath.Join(l.Source, wikiAudioDir) {
				return nil
			}
		default:
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		id := mediaID(path, info.Size(), info.ModTime().UnixNano())
		rel, _ := filepath.Rel(l.Source, path)
		r := recording{ID: id, Path: path, Relative: rel, Bytes: info.Size(), Modified: info.ModTime().UnixNano(), Work: filepath.Join(l.Data, "recordings", id)}
		title := strings.TrimSuffix(e.Name(), filepath.Ext(path))
		if m := youtubeSuffix.FindStringSubmatch(title); m != nil {
			r.YouTube = m[1]
			title = strings.TrimSuffix(title, m[0])
		}
		if m := seriesPrefix.FindStringSubmatch(title); m != nil {
			r.Series = m[1]
			title = strings.TrimPrefix(title, m[0])
		}
		if m := episodeNumber.FindStringSubmatch(title); m != nil {
			r.Episode = m[1]
			title = strings.Replace(title, m[0], "", 1)
		} else if m := localEpisodePrefix.FindStringSubmatch(title); m != nil {
			r.Episode = m[1]
			title = strings.TrimPrefix(title, m[0])
		}
		r.Episode = strings.TrimLeft(r.Episode, "0")
		r.Title = strings.TrimSpace(title)
		if r.Title == "" {
			r.Title = e.Name()
		}
		canonical[r.Work] = len(items)
		paths[path] = len(items)
		items = append(items, r)
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Adopt existing full-length runs in place, regardless of episode or directory name.
	err = filepath.WalkDir(l.Data, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			if path == l.Source || e.Name() == analysisVersions {
				return filepath.SkipDir
			}
			if filepath.Dir(path) == l.Data && slices.Contains([]string{"runtime", "lib", "voices", "previews"}, e.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if e.Name() != "transcript.json" {
			return nil
		}
		h, err := l.header(path)
		if err != nil {
			if index, ok := canonical[filepath.Dir(path)]; ok {
				items[index].Issue = err.Error()
			}
			// An unreadable legacy transcript cannot identify its original recording.
			return nil
		}
		idx, ok := paths[h.Source.Path]
		if !ok || h.ID == "" || h.Source.Start != 0 || h.Source.Duration != 0 {
			return nil
		}
		r := &items[idx]
		if h.Source.Bytes != r.Bytes || h.Source.Modified != r.Modified {
			return nil
		}
		// Prefer the canonical run, then the standard GPU models, then a complete/longer run.
		rank := func(dir string, v resultHeader) int {
			score := 0
			if dir == filepath.Join(l.Data, "recordings", r.ID) {
				score += 4
			}
			if v.ASR == "2b" && v.Diarizer == nemotronModel {
				score += 2
			}
			if v.Complete {
				score++
			}
			return score
		}
		dir := filepath.Dir(path)
		if r.Transcript.ID == "" || rank(dir, h) > rank(r.Work, r.Transcript) || rank(dir, h) == rank(r.Work, r.Transcript) && h.Processed > r.Transcript.Processed {
			r.Work = dir
			r.Transcript = h
		}
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for i := range items {
		r := &items[i]
		r.Edition, err = readEdition(r.Work)
		if err != nil {
			r.Issue = err.Error()
			continue
		}
		if r.Edition.Analysis != "" {
			h, err := l.header(filepath.Join(r.analysisDir(), "transcript.json"))
			if err != nil || !h.Complete || h.ID == "" || !r.fullSource(h.Source) {
				r.Issue = "再解析した文字起こしを読み取れません"
				r.Transcript = resultHeader{}
				continue
			}
			r.Transcript = h
		}
		if id := r.Edition.PendingAnalysis; id != "" {
			if h, err := l.header(filepath.Join(r.Work, analysisVersions, id, "transcript.json")); err == nil {
				r.Reanalyzed = h.Processed
			}
		}
		for name, dest := range map[string]*resultHeader{"topics.json": &r.Topics, "chapters.json": &r.Chapters, proofFile: &r.Proof} {
			h, err := l.header(filepath.Join(r.output(), name))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				r.Issue = err.Error()
				continue
			}
			if h.TranscriptID == r.Transcript.ID && h.Source == r.Transcript.Source {
				*dest = h
			}
		}
		r.Job, err = readLibraryJob(r.Work)
		if err != nil {
			r.Issue = err.Error()
		}
	}
	slices.SortFunc(items, func(a, b recording) int {
		ai, _ := strconv.ParseFloat(a.Episode, 64)
		bi, _ := strconv.ParseFloat(b.Episode, 64)
		if ai > bi {
			return -1
		}
		if ai < bi {
			return 1
		}
		return strings.Compare(a.Relative, b.Relative)
	})
	return items, nil
}
func (l *recordingLibrary) find(selector string) (recording, error) {
	return l.findRecording(selector, false)
}

func (l *recordingLibrary) findRecording(selector string, includeWikiAudio bool) (recording, error) {
	items, err := l.scanRecordings(includeWikiAudio)
	if err != nil {
		return recording{}, err
	}
	var found []recording
	for _, r := range items {
		if selector == r.ID || selector == r.Relative || selector == r.Path {
			return r, nil
		}
		if r.Episode != "" && strings.TrimLeft(strings.TrimPrefix(selector, "#"), "0") == r.Episode {
			found = append(found, r)
		}
	}
	if len(found) == 1 {
		return found[0], nil
	}
	if len(found) > 1 {
		return recording{}, fmt.Errorf("話数 %s の動画が複数あります。配信IDを指定してください", selector)
	}
	return recording{}, fmt.Errorf("配信 %q: %w", selector, os.ErrNotExist)
}

type libraryJob struct {
	Action  string `json:"action,omitempty"`
	Stage   string `json:"stage"`
	Running bool   `json:"running"`
	Error   string `json:"error,omitempty"`
}

func readLibraryJob(dir string) (libraryJob, error) {
	var job libraryJob
	b, err := os.ReadFile(filepath.Join(dir, "library-job.json"))
	if errors.Is(err, os.ErrNotExist) {
		return job, nil
	}
	if err != nil {
		return job, err
	}
	if err := json.Unmarshal(b, &job); err != nil {
		return job, err
	}
	if job.Running {
		f, err := os.Open(filepath.Join(dir, "library-job.lock"))
		if err != nil {
			return job, err
		}
		defer f.Close()
		if err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err == nil {
			job.Running = false
			job.Error = "処理が中断されました。保存済みの区間から再開できます。"
		} else if !errors.Is(err, syscall.EWOULDBLOCK) {
			return job, err
		}
	}
	return job, nil
}
func openLibrary(data, src string) (*recordingLibrary, error) {
	data, err := filepath.Abs(data)
	if err != nil {
		return nil, err
	}
	if src == "" {
		var cfg struct{ Source string }
		b, err := os.ReadFile(filepath.Join(data, "library.json"))
		if err != nil {
			return nil, fmt.Errorf("library init -source DIR で動画フォルダを指定してください: %w", err)
		}
		if err := json.Unmarshal(b, &cfg); err != nil {
			return nil, err
		}
		src = cfg.Source
	}
	if src == "" {
		return nil, errors.New("動画フォルダを指定してください")
	}
	src, err = filepath.Abs(src)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(src)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() || src == data {
		return nil, errors.New("動画フォルダと保存先には別々のディレクトリを指定してください")
	}
	return &recordingLibrary{Source: src, Data: data, endpoint: responsesURL, Voices: filepath.Join(data, "voices"), headers: map[string]cachedHeader{}}, nil
}

func libraryCommand(ctx context.Context, args []string) error {
	const usage = "usage: cieloli-clips library {init -source DIR|list|download [-audio-only] [-dry-run] EP...|wiki [-serial] [-dry-run] EP...|run ID...|transcribe ID...|match ID...|topics ID...|chapters ID...|proofread ID [CHAPTER...]|analyze ID...|reanalyze ID...|retopic ID...|export ID [CHAPTER...]} | serve [-port PORT]"
	action := args[0]
	args = args[1:]
	if action == "library" {
		if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
			fmt.Println(usage)
			return nil
		}
		action = args[0]
		args = args[1:]
	}
	f := flag.NewFlagSet(action, flag.ContinueOnError)
	data := f.String("data", ".cieloli", "analysis and library settings directory")
	src := f.String("source", "", "video directory (overrides library settings)")
	if action == "download" || action == "wiki" {
		return archiveCommand(ctx, f, args, data, src)
	}
	port := f.Int("port", 8770, "local web port")
	if err := f.Parse(args); err != nil {
		return err
	}
	if action == "init" && *src == "" {
		return errors.New(usage)
	}
	l, err := openLibrary(*data, *src)
	if err != nil {
		return err
	}
	switch action {
	case "init":
		if f.NArg() != 0 {
			return errors.New(usage)
		}
		return saveJSON(filepath.Join(l.Data, "library.json"), map[string]string{"source": l.Source})
	case "list":
		if f.NArg() != 0 {
			return errors.New(usage)
		}
		items, err := l.recordings()
		if err != nil {
			return err
		}
		for _, r := range items {
			fmt.Printf("%s\t%s\t%s\n", r.ID, r.State(), r.Relative)
		}
		return nil
	case "serve":
		if f.NArg() != 0 || *port < 0 || *port > 65535 {
			return errors.New(usage)
		}
		return serveLibrary(ctx, l, *port)
	case "run", "transcribe", "match", "topics", "chapters", "proofread", "analyze", "reanalyze", "retopic", "export":
		if f.NArg() == 0 {
			return errors.New(usage)
		}
		ids := f.Args()
		var selected []string
		if action == "export" || action == "proofread" {
			selected = ids[1:]
			ids = ids[:1]
		}
		var recordings []recording
		for _, id := range ids {
			// An explicit Wiki audio path can be resumed without starting paid extraction.
			audio := action == "transcribe" && strings.EqualFold(filepath.Ext(id), ".mka")
			r, err := l.findRecording(id, audio)
			if err != nil {
				return err
			}
			recordings = append(recordings, r)
		}
		for _, r := range recordings {
			do, err := l.prepareJob(ctx, r, action, selected)
			if err != nil {
				return err
			}
			if err = do(); err != nil {
				return err
			}
			r.Edition, err = readEdition(r.Work)
			if err != nil {
				return err
			}
			if action == "analyze" || action == "reanalyze" || action == "transcribe" || action == "match" {
				fmt.Println(r.analysisDir())
			} else {
				fmt.Println(r.output())
			}
		}
		return nil
	default:
		return errors.New(usage)
	}
}
