package main

import (
	"archive/zip"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

//go:embed library.html.tmpl
var libraryHTML string

//go:embed library.css
var libraryCSS string

//go:embed library.js
var libraryJS string
var libraryPage = template.Must(template.New("library").Funcs(template.FuncMap{"clock": clockTime}).Parse(libraryHTML))

type libraryWeb struct {
	l        *recordingLibrary
	ctx      context.Context
	jobs     sync.WaitGroup
	mu       sync.Mutex
	index    map[string]recording
	reviewID string
	review   http.Handler
}
type transcriptPage struct {
	Query, Previous, Next string
	Page, Pages, Matches  int
	Lines                 []topicQuote
}
type libraryView struct {
	Reader                           *transcriptPage
	ProofReview                      *subtitleProof
	Differences                      map[string][]proofDifference
	Source                           string
	Items                            []recording
	Ready, Pending                   int
	Record                           *recording
	Book                             chapterCatalog
	Exports                          []string
	Steps                            []libraryStep
	Named, People, Mixed, Candidates int
	GroupIDs, Groups                 int
}

func (w *libraryWeb) scan() ([]recording, error) {
	items, err := w.l.recordings()
	if err != nil {
		return nil, err
	}
	index := make(map[string]recording, len(items))
	for _, r := range items {
		index[r.ID] = r
	}
	w.mu.Lock()
	w.index = index
	w.mu.Unlock()
	return items, nil
}
func (w *libraryWeb) lookup(req *http.Request) (recording, error) {
	id := req.PathValue("id")
	// A grid of covers or a video seek should not traverse the library per byte range.
	if req.Method == "GET" || req.Method == "HEAD" {
		if view := req.PathValue("view"); view == "media" || view == "preview" || strings.Contains(req.URL.Path, "/speakers/r/") {
			w.mu.Lock()
			r, ok := w.index[id]
			w.mu.Unlock()
			if ok {
				stat, err := os.Stat(r.Path)
				if err == nil && stat.Size() == r.Bytes && stat.ModTime().UnixNano() == r.Modified {
					return r, nil
				}
			}
		}
	}
	items, err := w.scan()
	if err != nil {
		return recording{}, err
	}
	for _, r := range items {
		if r.ID == id {
			return r, nil
		}
	}
	return recording{}, os.ErrNotExist
}
func (w *libraryWeb) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /assets/library.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		io.WriteString(w, libraryCSS)
	})
	mux.HandleFunc("GET /assets/library.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		io.WriteString(w, libraryJS)
	})
	mux.HandleFunc("GET /{$}", func(out http.ResponseWriter, req *http.Request) {
		items, err := w.scan()
		if err != nil {
			webError(out, err)
			return
		}
		page := libraryView{Source: w.l.Source, Items: items}
		for _, r := range items {
			if r.State() == "章作成済み" {
				page.Ready++
			}
			if r.State() == "未解析" {
				page.Pending++
			}
		}
		renderLibrary(out, page)
	})
	for _, route := range []string{"GET /recordings/{id}", "GET /recordings/{id}/{view}", "POST /recordings/{id}/jobs", "GET /recordings/{id}/exports/{set}", "/recordings/{id}/speakers/"} {
		mux.HandleFunc(route, func(out http.ResponseWriter, req *http.Request) {
			r, err := w.lookup(req)
			if err != nil {
				webError(out, err)
				return
			}
			switch {
			case req.Method == "POST" && req.URL.Path == r.Base()+"/jobs":
				req.Body = http.MaxBytesReader(out, req.Body, 16<<10)
				if err := req.ParseForm(); err != nil {
					http.Error(out, "フォームを読み取れません", 400)
					return
				}
				action := req.PostForm.Get("action")
				if req.PostForm.Get("analysis") != r.Edition.Analysis {
					http.Error(out, "解析結果が更新されました。配信を開き直してください", 409)
					return
				}
				if (action == "run" || action == "topics" || action == "chapters" || action == "proofread" || action == "proof-selection" || action == "export" || action == "selection" || action == "retopic") && req.PostForm.Get("edition") != r.Edition.Active {
					http.Error(out, "目次が更新されました。配信を開き直してください", 409)
					return
				}
				var ids []string
				if action == "selection" || action == "proof-selection" {
					ids = req.PostForm["chapter"]
					if len(ids) == 0 {
						http.Error(out, "章を選んでください", 400)
						return
					}
					if action == "proof-selection" {
						action = "proofread"
					} else {
						action = "export"
					}
				}
				if err := w.startJob(r, action, ids); err != nil {
					webError(out, err)
					return
				}
				http.Redirect(out, req, r.Base(), http.StatusSeeOther)
			case strings.HasPrefix(req.URL.Path, r.Base()+"/speakers/"):
				w.serveReview(out, req, r)
			case req.PathValue("set") != "":
				w.serveExport(out, req, r)
			default:
				w.view(out, req, r)
			}
		})
	}
	return localHandler(mux)
}
func (w *libraryWeb) startJob(r recording, action string, ids []string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ctx.Err(); err != nil {
		return err
	}
	task, err := w.l.prepareJob(w.ctx, r, action, ids)
	if err != nil {
		return err
	}
	w.jobs.Add(1)
	go func() {
		defer w.jobs.Done()
		if err := task(); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}()
	return nil
}
func webError(w http.ResponseWriter, err error) {
	code := http.StatusBadRequest
	if errors.Is(err, os.ErrNotExist) {
		code = 404
	}
	if errors.Is(err, syscall.EWOULDBLOCK) {
		code = 409
	}
	http.Error(w, err.Error(), code)
}
func renderLibrary(w http.ResponseWriter, page libraryView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := libraryPage.Execute(w, page); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
}
func (w *libraryWeb) view(out http.ResponseWriter, req *http.Request, r recording) {
	switch req.PathValue("view") {
	case "":
		page := libraryView{Source: w.l.Source, Record: &r}
		if r.Chapters.Complete {
			b, err := readBook(r)
			if err != nil {
				webError(out, err)
				return
			}
			page.Book = b
		}
		if r.Transcript.Complete {
			t, err := loadTranscript(filepath.Join(r.analysisDir(), "transcript.json"))
			if err != nil {
				webError(out, err)
				return
			}
			names, err := resolveNames(t, w.l.Voices)
			if err != nil {
				webError(out, err)
				return
			}
			people := make(map[string]bool)
			groups := make(map[string]bool)
			for _, n := range names {
				if n.Group != "" {
					groups[n.Group] = true
					page.GroupIDs++
				}
				switch {
				case n.Mixed:
					page.Mixed++
				case n.Suggested:
					page.Candidates++
				case n.Name != "":
					page.Named++
					people[n.Name] = true
				}
			}
			page.People = len(people)
			page.Groups = len(groups)
		}
		dirs, err := os.ReadDir(r.output())
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			webError(out, err)
			return
		}
		for _, d := range dirs {
			if d.IsDir() && exportDirPattern.MatchString(d.Name()) {
				dir := filepath.Join(r.output(), d.Name())
				xml, err := regularOutput(filepath.Join(dir, "timeline.xml"))
				if err != nil {
					webError(out, err)
					return
				}
				srt, err := regularOutput(filepath.Join(dir, "captions.srt"))
				if err != nil {
					webError(out, err)
					return
				}
				tracks, err := os.Stat(filepath.Join(dir, speakerTracksDir))
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					webError(out, err)
					return
				}
				if xml && srt && tracks != nil && tracks.IsDir() {
					page.Exports = append(page.Exports, d.Name())
				}
			}
		}
		page.Steps, err = recordingSteps(r, page.Exports)
		if err != nil {
			webError(out, err)
			return
		}
		renderLibrary(out, page)
	case "media":
		out.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		http.ServeFile(out, req, r.Path)
	case "preview":
		w.preview(out, req, r)
	case "chapters":
		b, err := readBook(r)
		if err != nil {
			webError(out, err)
			return
		}
		out.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := renderChapterHTML(out, b.Source, b.Chapters, b.Gaps, r.Base()); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	case "proofread", proofFile, "proofread.srt":
		if r.Proof.Format != proofFormat {
			http.NotFound(out, req)
			return
		}
		if req.PathValue("view") == proofFile {
			out.Header().Set("Content-Disposition", `attachment; filename="subtitle-proof.json"`)
			http.ServeFile(out, req, filepath.Join(r.output(), proofFile))
			return
		}
		book, err := readBook(r)
		if err != nil {
			webError(out, err)
			return
		}
		t, err := loadTranscript(filepath.Join(r.analysisDir(), "transcript.json"))
		if err != nil {
			webError(out, err)
			return
		}
		p, err := loadProof(r.output(), t, book)
		if err != nil {
			webError(out, err)
			return
		}
		names, err := resolveNames(t, w.l.Voices)
		if err != nil {
			webError(out, err)
			return
		}
		t = orderedTranscript(t)
		if req.PathValue("view") == "proofread" {
			diffs := map[string][]proofDifference{}
			for i, ch := range book.Chapters {
				diffs[ch.ID] = p.Chapters[ch.ID].differences(chapterTranscript(t, book.Chapters, i), names)
			}
			renderLibrary(out, libraryView{Record: &r, Book: book, ProofReview: &p, Differences: diffs})
			return
		}
		out.Header().Set("Content-Type", "application/x-subrip; charset=utf-8")
		out.Header().Set("Content-Disposition", `attachment; filename="proofread.srt"`)
		if err := p.writeSRT(out, t, book.Chapters, names); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	case "transcript", "transcript.srt", "transcript.json":
		if !r.Transcript.Complete {
			http.NotFound(out, req)
			return
		}
		path := filepath.Join(r.analysisDir(), "transcript.json")
		if req.PathValue("view") == "transcript.json" {
			out.Header().Set("Content-Disposition", `attachment; filename="transcript.json"`)
			http.ServeFile(out, req, path)
			return
		}
		t, err := loadTranscript(path)
		if err != nil {
			webError(out, err)
			return
		}
		names, err := resolveNames(t, w.l.Voices)
		if err != nil {
			webError(out, err)
			return
		}
		if req.PathValue("view") == "transcript" {
			q := req.URL.Query().Get("q")
			page, _ := strconv.Atoi(req.URL.Query().Get("page"))
			view := transcriptPage{Query: q}
			var lines []topicQuote
			for _, c := range cues(t) {
				name := who(c.Speakers, names)
				if contains(name+" "+c.Text, q) {
					lines = append(lines, topicQuote{timeRange{c.Start, c.End}, name, c.Text})
				}
			}
			const size = 75
			view.Matches = len(lines)
			view.Pages = max(1, (len(lines)+size-1)/size)
			view.Page = min(max(1, page), view.Pages)
			start := (view.Page - 1) * size
			view.Lines = lines[start:min(start+size, len(lines))]
			link := func(n int) string {
				return r.Base() + "/transcript?" + url.Values{"page": {strconv.Itoa(n)}, "q": {q}}.Encode()
			}
			if view.Page > 1 {
				view.Previous = link(view.Page - 1)
			}
			if view.Page < view.Pages {
				view.Next = link(view.Page + 1)
			}
			renderLibrary(out, libraryView{Record: &r, Reader: &view})
			return
		}
		out.Header().Set("Content-Type", "application/x-subrip; charset=utf-8")
		out.Header().Set("Content-Disposition", `attachment; filename="transcript.srt"`)
		if err := writeTranscript(out, t, names, "", "srt"); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	default:
		http.NotFound(out, req)
	}
}
func (w *libraryWeb) serveReview(out http.ResponseWriter, req *http.Request, r recording) {
	if !r.Transcript.Complete {
		http.NotFound(out, req)
		return
	}
	w.mu.Lock()
	if w.reviewID != r.ID+r.Transcript.ID {
		t, err := loadTranscript(filepath.Join(r.analysisDir(), "transcript.json"))
		if err != nil {
			w.mu.Unlock()
			webError(out, err)
			return
		}
		w.review = recordingReviewHandler(t, w.l.Voices, r.Base())
		w.reviewID = r.ID + r.Transcript.ID
	}
	h := w.review
	w.mu.Unlock()
	http.StripPrefix(r.Base()+"/speakers", h).ServeHTTP(out, req)
}

func (w *libraryWeb) preview(out http.ResponseWriter, req *http.Request, r recording) {
	dir := filepath.Join(w.l.Data, "previews")
	path := filepath.Join(dir, r.ID+".jpg")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		if err = os.MkdirAll(dir, 0755); err != nil {
			webError(out, err)
			return
		}
		err = atomicDocument(path, func(dest io.Writer) error {
			for _, start := range []string{"90", "0"} {
				cmd := exec.CommandContext(req.Context(), "ffmpeg", "-v", "error", "-nostdin", "-ss", start, "-i", r.Path, "-map", "0:v:0", "-frames:v", "1", "-an", "-vf", "scale=640:-2", "-threads", "1", "-c:v", "mjpeg", "-f", "image2pipe", "pipe:1")
				data, err := cmd.Output()
				if req.Context().Err() != nil {
					return req.Context().Err()
				}
				if err == nil && len(data) > 0 {
					_, err = dest.Write(data)
					return err
				}
			}
			return errors.New("プレビュー画像を取得できません")
		})
		if err != nil {
			webError(out, err)
			return
		}
	}
	out.Header().Set("Cache-Control", "private, max-age=604800")
	http.ServeFile(out, req, path)
}
func (w *libraryWeb) serveExport(out http.ResponseWriter, req *http.Request, r recording) {
	set := req.PathValue("set")
	if !exportDirPattern.MatchString(set) {
		http.NotFound(out, req)
		return
	}
	dir := filepath.Join(r.output(), set)
	// Keep the ZIP consistent with a simultaneous refresh, including a legacy CLI export.
	if _, err := os.Stat(filepath.Join(dir, "timeline.xml")); err != nil {
		webError(out, err)
		return
	}
	lock, err := lockOutput(dir)
	if err != nil {
		webError(out, err)
		return
	}
	defer lock.Close()
	files := []string{"timeline.xml", "captions.srt"}
	tracks, err := os.ReadDir(filepath.Join(dir, speakerTracksDir))
	if err != nil {
		webError(out, err)
		return
	}
	for _, track := range tracks {
		if track.Type().IsRegular() && generatedTrackName.MatchString(track.Name()) {
			files = append(files, filepath.Join(speakerTracksDir, track.Name()))
		}
	}
	out.Header().Set("Content-Type", "application/zip")
	out.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-%s.zip"`, r.ID, set))
	archive := zip.NewWriter(out)
	for _, name := range files {
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return
		}
		part, err := archive.Create(name)
		if err == nil {
			_, err = io.Copy(part, f)
		}
		f.Close()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return
		}
	}
	if err := archive.Close(); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
}
func serveLibrary(ctx context.Context, l *recordingLibrary, port int) error {
	ctx, cancel := context.WithCancel(ctx)
	web := libraryWeb{l: l, ctx: ctx}
	err := serveLocal(ctx, port, "配信ライブラリ", web.handler())
	web.mu.Lock()
	cancel()
	web.mu.Unlock()
	web.jobs.Wait()
	return err
}
