package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

//go:embed label_review.html.tmpl
var labelReviewHTML string

//go:embed separation.js
var separationJS string

//go:embed label_audit.js
var labelAuditJS string

var labelReviewPage = template.Must(template.New("label review").Parse(labelReviewHTML))

const reviewContextMS = 3000

type voiceExcerpt struct {
	timeRange
	Overlap  bool     `json:"overlap,omitempty"`
	Text     string   `json:"text,omitempty"`
	Speakers []string `json:"speakers,omitempty"`
	PairTurn *int     `json:"pair_turn,omitempty"`
}

type reviewVoice struct {
	ID            string           `json:"id"`
	Excerpts      []voiceExcerpt   `json:"excerpts"`
	Name          string           `json:"name"`
	StoredName    string           `json:"stored_name"`
	Automatic     bool             `json:"automatic,omitempty"`
	Mixed         bool             `json:"mixed,omitempty"`
	Suggestion    string           `json:"suggestion,omitempty"`
	Reference     string           `json:"reference,omitempty"`
	Score         float64          `json:"score,omitempty"`
	Remember      bool             `json:"remember,omitempty"`
	CanRemember   bool             `json:"can_remember"`
	Group         []string         `json:"group,omitempty"`
	Audit         *labelAudit      `json:"audit,omitempty"`
	OverlapTurn   *int             `json:"overlap_turn,omitempty"`
	CaptionWeight float64          `json:"caption_weight,omitempty"`
	Priority      bool             `json:"priority,omitempty"`
	Separated     *separatedSample `json:"separated_sample,omitempty"`
}

// End times can overlap. The running maximum lets a lookup include words
// that started before the selected excerpt, including zero-duration tokens.
func reviewWordEnds(words []word) []int64 {
	ends := make([]int64, len(words))
	var latest int64
	for i, w := range words {
		latest = max(latest, w.End, w.Start+1)
		ends[i] = latest
	}
	return ends
}

func excerptText(t transcript, ends []int64, id string, e timeRange) string {
	var text string
	j := sort.Search(len(ends), func(i int) bool { return ends[i] > e.Start })
	for ; j < len(t.Words) && t.Words[j].Start < e.End; j++ {
		w := t.Words[j]
		if max(w.End, w.Start+1) > e.Start && slices.Contains(w.Speakers, id) {
			text = joinText(text, w.Text, t.Source.Language)
		}
	}
	return text
}

// Long solo turns make the clearest examples. Prefer examples from different
// moments so a reviewer can also hear whether a cluster contains mixed voices.
func reviewVoices(t transcript) []reviewVoice {
	turns := make(map[string][]int)
	longestPair := map[string]int{}
	for i, s := range t.Turns {
		if s.End > s.Start {
			for _, id := range s.Speakers {
				turns[id] = append(turns[id], i)
				if canSeparate(s) {
					j, ok := longestPair[id]
					if !ok || s.End-s.Start > t.Turns[j].End-t.Turns[j].Start {
						longestPair[id] = i
					}
				}
			}
		}
	}
	voices := make([]reviewVoice, 0, len(t.Speakers))
	ends := reviewWordEnds(t.Words)
	for _, sp := range t.Speakers {
		spans := turns[sp.ID]
		slices.SortStableFunc(spans, func(i, j int) int {
			a, b := t.Turns[i], t.Turns[j]
			if (len(a.Speakers) == 1) != (len(b.Speakers) == 1) {
				return len(a.Speakers) - len(b.Speakers)
			}
			return int((b.End - b.Start) - (a.End - a.Start))
		})
		v := reviewVoice{ID: sp.ID, CanRemember: len(sp.Vector) > 0, Excerpts: []voiceExcerpt{}}
		if j, ok := longestPair[sp.ID]; ok {
			v.OverlapTurn = &j
		}
		for _, separation := range []int64{15000, 1} {
			for _, index := range spans {
				s := t.Turns[index]
				if len(v.Excerpts) == 3 || (len(t.Turns[spans[0]].Speakers) == 1 && len(s.Speakers) > 1) {
					break
				}
				if slices.ContainsFunc(v.Excerpts, func(e voiceExcerpt) bool { return s.Start > e.Start-separation && s.Start < e.Start+separation }) {
					continue
				}
				e := voiceExcerpt{timeRange: timeRange{s.Start, min(s.End, s.Start+8000)}, Overlap: len(s.Speakers) > 1, Speakers: s.Speakers}
				if canSeparate(s) {
					e.PairTurn = &index
				}
				v.Excerpts = append(v.Excerpts, e)
			}
		}
		if len(v.Excerpts) == 0 {
			start := max(sp.Sample, t.Source.Start)
			if end := min(start+5000, t.Source.Start+t.Processed); end > start {
				v.Excerpts = append(v.Excerpts, voiceExcerpt{timeRange: timeRange{start, end}})
			}
		}
		for n, e := range v.Excerpts {
			v.Excerpts[n].Text = excerptText(t, ends, sp.ID, e.timeRange)
		}
		voices = append(voices, v)
	}
	prioritizeCaptionVoices(voices, t.Words)
	return voices
}

// Rank once over the entire recording, so finishing a priority ID doesn't
// silently add another one to the queue. Split overlapping words across IDs.
func prioritizeCaptionVoices(voices []reviewVoice, words []word) {
	weights := map[string]float64{}
	for _, w := range words {
		if len(w.Speakers) == 0 {
			continue
		}
		share := float64(utf8.RuneCountInString(strings.TrimSpace(w.Text))) / float64(len(w.Speakers))
		for _, id := range w.Speakers {
			weights[id] += share
		}
	}
	var total float64
	ranked := make([]int, len(voices))
	for i := range voices {
		ranked[i] = i
		voices[i].CaptionWeight = weights[voices[i].ID]
		total += voices[i].CaptionWeight
	}
	sort.SliceStable(ranked, func(i, j int) bool { return voices[ranked[i]].CaptionWeight > voices[ranked[j]].CaptionWeight })
	var covered float64
	for _, i := range ranked {
		if total > 0 && covered >= total*0.8 {
			break
		}
		voices[i].Priority = true
		covered += voices[i].CaptionWeight
	}
}

func labelReviewHandler(t transcript, store string) http.Handler {
	return recordingReviewHandler(t, store, "")
}

func recordingReviewHandler(t transcript, store, base string) http.Handler {
	separator := newReviewSeparator()
	voices := reviewVoices(t)
	byID := make(map[string]reviewVoice, len(voices))
	for _, v := range voices {
		byID[v.ID] = v
	}
	reviewRows := func(audit bool) ([]reviewVoice, error) {
		res, err := resolveVoices(t, store)
		if err != nil {
			return nil, err
		}
		rows := slices.Clone(voices)
		var checks map[string]*labelAudit
		if audit {
			checks = auditLabels(t, res)
		}
		groups := make(map[string][]string)
		for _, group := range speakerGroups(t, res, reviewGroupSimilarity) {
			for _, id := range group {
				groups[id] = group
			}
		}
		for i, v := range rows {
			rows[i].Audit = checks[v.ID]
			rows[i].Group = groups[v.ID]
			a := res.labels[v.ID]
			rows[i].Separated = a.Separated
			rows[i].CanRemember = (v.CanRemember || len(a.referenceSample(speaker{}).Vector) > 0) && !a.Mixed
			rows[i].StoredName, rows[i].Remember, rows[i].Mixed = a.Name, rows[i].CanRemember && len(a.Vector) > 0, a.Mixed
			n := res.identity(v.ID)
			if !n.Suggested {
				rows[i].Name = n.Name
			}
			if c, ok := res.candidates[v.ID]; ok {
				rows[i].Automatic = c.strong
				if !c.strong {
					rows[i].Suggestion, rows[i].Score = c.name, c.score
					for _, ref := range c.Supports {
						if ref.Recording == t.ID {
							rows[i].Reference = ref.ID
							break
						}
					}
				}
			}
		}
		return rows, nil
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /separation.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		fmt.Fprint(w, separationJS)
	})
	mux.HandleFunc("GET /audit.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		fmt.Fprint(w, labelAuditJS)
	})
	mux.HandleFunc("GET /r/{recording}/turns/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if _, ok := byID[id]; !ok || r.PathValue("recording") != t.ID {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(auditTurns(t, id))
	})
	mux.HandleFunc("GET /r/{recording}/separation/{index}", func(w http.ResponseWriter, r *http.Request) {
		i, err := strconv.Atoi(r.PathValue("index"))
		if r.PathValue("recording") != t.ID || err != nil || i < 0 || i >= len(t.Turns) || !canSeparate(t.Turns[i]) {
			http.NotFound(w, r)
			return
		}
		clip, err := separator.run(r.Context(), t, i)
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		if q := r.URL.Query().Get("channel"); q != "" {
			channel, err := strconv.Atoi(q)
			if err != nil || channel < 1 || channel > 2 {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "audio/wav")
			http.ServeContent(w, r, "separated.wav", time.Time{}, bytes.NewReader(clip.Tracks[channel-1].WAV))
			return
		}
		res, err := resolveVoices(t, store)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		for j, track := range clip.Tracks {
			clip.Tracks[j].Suggestion = matchVoice(track.vector, res.references).name
		}
		if clip.Tracks[0].Suggestion == clip.Tracks[1].Suggestion {
			clip.Tracks[0].Suggestion = ""
			clip.Tracks[1].Suggestion = ""
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(clip)
	})
	mux.HandleFunc("GET /r/{recording}/voices", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("recording") != t.ID {
			http.NotFound(w, r)
			return
		}
		rows, err := reviewRows(r.URL.Query().Get("audit") == "1")
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(rows)
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		audit := r.URL.Query().Get("audit") == "1"
		rows, err := reviewRows(audit)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if err := labelReviewPage.Execute(w, struct {
			Name, Recording, Base string
			ContextMS             int
			Voices                []reviewVoice
			Audit                 bool
		}{filepath.Base(t.Source.Path), t.ID, base, reviewContextMS, rows, audit}); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	})
	mux.HandleFunc("GET /r/{recording}/media", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("recording") != t.ID {
			http.NotFound(w, r)
			return
		}
		// Serve byte ranges from the original so a browser can seek in long recordings.
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		http.ServeFile(w, r, t.Source.Path)
	})
	mux.HandleFunc("GET /r/{recording}/audio/{id}/{index}", func(w http.ResponseWriter, r *http.Request) {
		v, ok := byID[r.PathValue("id")]
		i, err := strconv.Atoi(r.PathValue("index"))
		if r.PathValue("recording") != t.ID || !ok || err != nil || i < 0 {
			http.NotFound(w, r)
			return
		}
		var e timeRange
		if r.URL.Query().Get("turn") == "1" {
			if i >= len(t.Turns) || !slices.Contains(t.Turns[i].Speakers, v.ID) || t.Turns[i].End <= t.Turns[i].Start {
				http.NotFound(w, r)
				return
			}
			e = timeRange{t.Turns[i].Start, t.Turns[i].End}
		} else {
			if i >= len(v.Excerpts) {
				http.NotFound(w, r)
				return
			}
			e = v.Excerpts[i].timeRange
		}
		if r.URL.Query().Get("context") == "1" {
			e.Start = max(0, e.Start-reviewContextMS)
			e.End += reviewContextMS
		}
		f, err := os.CreateTemp("", "cieloli-voice-*.wav")
		if err != nil {
			http.Error(w, "試聴用の音声を作成できません。", 500)
			return
		}
		defer os.Remove(f.Name())
		defer f.Close()
		// FFmpeg writes a seekable WAV header, and only the selected few seconds
		// are served. This works for source containers the browser cannot play.
		args := append(audioDecodeArgs(t.Source.Path, e.Start, e.End-e.Start), "-f", "wav", "-y", f.Name())
		cmd := exec.CommandContext(r.Context(), "ffmpeg", args...)
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			http.Error(w, "元ファイルから音声を読み出せません。", 500)
			return
		}
		w.Header().Set("Content-Type", "audio/wav")
		http.ServeContent(w, r, "sample.wav", time.Time{}, f)
	})
	mux.HandleFunc("POST /r/{recording}/label/{id}", func(w http.ResponseWriter, r *http.Request) {
		v, ok := byID[r.PathValue("id")]
		if r.PathValue("recording") != t.ID || !ok {
			http.NotFound(w, r)
			return
		}
		var answer struct {
			labelState
			Previous      *string
			PreviousMixed bool
			Remember      bool
			Sample        *separatedSample `json:"separated_sample"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&answer); err != nil || answer.Previous == nil {
			http.Error(w, "回答を読み取れません。", 400)
			return
		}
		answer.Name = strings.TrimSpace(answer.Name)
		previous := labelState{Name: *answer.Previous, Mixed: answer.PreviousMixed}
		if !answer.labelState.validChange(answer.Remember, &previous) {
			http.Error(w, "名前と声の登録設定を確認してください。", 400)
			return
		}
		var sample *reviewedSample
		if selected := answer.Sample; selected != nil {
			i := selected.Turn
			if previous.Mixed || answer.Mixed || answer.Name == "" || selected.Channel < 1 || selected.Channel > 2 || i < 0 || i >= len(t.Turns) || !canSeparate(t.Turns[i]) || !slices.Contains(t.Turns[i].Speakers, v.ID) || t.EmbeddingModel != embeddingModel {
				http.Error(w, "このIDの2人同時発話と分離音を選んでください。", 400)
				return
			}
			clip, err := separator.run(r.Context(), t, i)
			if err != nil {
				http.Error(w, err.Error(), 503)
				return
			}
			vector := clip.Tracks[selected.Channel-1].vector
			if len(vector) == 0 {
				http.Error(w, "声の見本に使える発話が足りません。", 400)
				return
			}
			sample = &reviewedSample{*selected, speaker{ID: v.ID, Sample: clip.Start, Vector: vector}}
		}
		if err := saveReviewedLabel(t, store, v.ID, answer.labelState, answer.Remember, &previous, sample); err != nil {
			if errors.Is(err, errLabelChanged) {
				http.Error(w, "この話者はすでに更新されています。ページを再読み込みしてください。", 409)
				return
			}
			if errors.Is(err, errNoVoiceSample) {
				http.Error(w, "声の見本に使える発話がありません。", 400)
				return
			}
			fmt.Fprintln(os.Stderr, err)
			http.Error(w, "名前を保存できませんでした。", 500)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return localHandler(mux)
}

func localHandler(h http.Handler) http.Handler {
	sameOrigin := http.NewCrossOriginProtection().Handler(h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		if host != "127.0.0.1" && host != "localhost" {
			http.Error(w, "local requests only", http.StatusForbidden)
			return
		}
		sameOrigin.ServeHTTP(w, r)
	})
}

func serveLabelReview(ctx context.Context, path, store string, port int) error {
	t, err := loadTranscript(path)
	if err != nil {
		return err
	}
	stat, err := os.Stat(t.Source.Path)
	if err != nil {
		return err
	}
	if !stat.Mode().IsRegular() {
		return errors.New("source must be a local media file")
	}
	return serveLocal(ctx, port, "話者を試聴して名前を付ける", labelReviewHandler(t, store))
}

func serveLocal(ctx context.Context, port int, title string, h http.Handler) error {
	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return err
	}
	defer listener.Close()
	server := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	cancel := context.AfterFunc(ctx, func() { server.Close() })
	defer cancel()
	fmt.Fprintf(os.Stderr, "%s  http://%s/\n", title, listener.Addr())
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
