package main

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/template"
	"unicode"
)

// FCP 7 represents frame rates by an integer timebase and a 1000/1001 flag.
type editRate struct {
	Base int64
	NTSC bool
}

func parseEditRate(value string) (editRate, error) {
	n, d, _ := strings.Cut(value, "/")
	num, err1 := strconv.ParseInt(n, 10, 32)
	den, err2 := strconv.ParseInt(d, 10, 32)
	if err1 == nil && err2 == nil && num > 0 && den > 0 {
		if num%den == 0 {
			return editRate{Base: num / den}, nil
		}
		if num*1001%(den*1000) == 0 {
			return editRate{Base: num * 1001 / (den * 1000), NTSC: true}, nil
		}
	}
	return editRate{}, fmt.Errorf("video frame rate %q cannot be represented in Final Cut Pro 7 XML", value)
}

func (r editRate) scaleMS() int64 {
	if r.NTSC {
		return 1001
	}
	return 1000
}

func (r editRate) frame(ms int64) int64 { return (ms*r.Base + r.scaleMS()/2) / r.scaleMS() }
func (r editRate) millis(f int64) int64 { return (f*r.scaleMS() + r.Base/2) / r.Base }

type editMedia struct {
	Name, URL, Field   string
	Rate               editRate
	Width, Height      int
	SampleHz, Channels int
	Frames             int64
}

func editFileURL(path string) string {
	// Match the drive URL emitted by Premiere on Windows, including the escaped colon.
	if len(path) > 7 && strings.HasPrefix(path, "/mnt/") && path[6] == '/' {
		drive := strings.ToUpper(path[5:6])
		if drive >= "A" && drive <= "Z" {
			return "file://localhost/" + drive + "%3a" + (&url.URL{Path: path[6:]}).EscapedPath()
		}
	}
	return (&url.URL{Scheme: "file", Host: "localhost", Path: path}).String()
}

func probeEditMedia(ctx context.Context, src source) (editMedia, error) {
	m := editMedia{Name: filepath.Base(src.Path), URL: editFileURL(src.Path), Field: "none"}
	stat, err := os.Stat(src.Path)
	if err != nil {
		return m, err
	}
	if stat.Size() != src.Bytes || stat.ModTime().UnixNano() != src.Modified {
		return m, fmt.Errorf("source has changed since transcription: %s", src.Path)
	}
	var probe struct {
		Streams []struct {
			Type        string `json:"codec_type"`
			FPS         string `json:"r_frame_rate"`
			SAR         string `json:"sample_aspect_ratio"`
			Field       string `json:"field_order"`
			Hz          string `json:"sample_rate"`
			Disposition struct {
				Picture int `json:"attached_pic"`
			} `json:"disposition"`
			Duration                string
			Width, Height, Channels int
		}
		Format struct{ Duration string }
	}
	data, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-show_streams", "-show_format", "-of", "json", src.Path).Output()
	if err != nil {
		return m, fmt.Errorf("ffprobe %s: %w", src.Path, err)
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return m, err
	}
	duration := probe.Format.Duration
	for _, s := range probe.Streams {
		switch {
		case s.Type == "video" && s.Disposition.Picture == 0 && m.Width == 0:
			m.Rate, err = parseEditRate(s.FPS)
			if err != nil {
				return m, err
			}
			if s.SAR != "" && s.SAR != "N/A" && s.SAR != "1:1" {
				return m, fmt.Errorf("unsupported video pixel aspect ratio %s", s.SAR)
			}
			m.Width, m.Height = s.Width, s.Height
			switch s.Field {
			case "tt", "bt":
				m.Field = "upper"
			case "bb", "tb":
				m.Field = "lower"
			}
			if s.Duration != "" && s.Duration != "N/A" {
				duration = s.Duration
			}
		case s.Type == "audio" && m.Channels == 0:
			m.Channels = s.Channels
			m.SampleHz, err = strconv.Atoi(s.Hz)
			if err != nil {
				return m, fmt.Errorf("invalid audio sample rate %q", s.Hz)
			}
		}
	}
	seconds, err := strconv.ParseFloat(duration, 64)
	if err != nil || !(seconds > 0) || math.IsInf(seconds, 0) || m.Width <= 0 || m.Height <= 0 || m.Channels <= 0 || m.SampleHz <= 0 {
		return m, errors.New("expected video with a known duration and an audio stream")
	}
	m.Frames = int64(math.Round(seconds * 1000 * float64(m.Rate.Base) / float64(m.Rate.scaleMS())))
	return m, nil
}

type chapterCut struct {
	ID                  string
	Name                string
	In, Out, Start, End int64 // source and sequence frames, exclusive ends
	FromMS, ToMS        int64 // original (unrounded) word boundaries
}

func chapterCuts(t transcript, chapters []chapter, m editMedia, ids []string) ([]chapterCut, error) {
	if len(chapters) == 0 || t.Processed <= 0 {
		return nil, errors.New("no chapters or analyzed material to export")
	}
	endMS := m.Rate.millis(m.Frames)
	if t.Source.Duration > 0 {
		endMS = min(endMS, t.Source.Start+t.Processed)
	}
	var cuts []chapterCut
	byID := make(map[string]chapterCut, len(chapters))
	for i, ch := range chapters {
		from, to := ch.Start, endMS
		if i == 0 {
			from = t.Source.Start
		}
		if i+1 < len(chapters) {
			to = chapters[i+1].Start
		}
		in, out := m.Rate.frame(from), min(m.Frames, m.Rate.frame(to))
		_, exists := byID[ch.ID]
		if ch.ID == "" || exists || ch.Start < from || ch.Start >= to || ch.End <= ch.Start || in >= out {
			return nil, fmt.Errorf("invalid chapter boundary or ID at %q", ch.ID)
		}
		c := chapterCut{ID: ch.ID, Name: ch.ID + " " + ch.Title, In: in, Out: out, FromMS: from, ToMS: to}
		byID[ch.ID] = c
		cuts = append(cuts, c)
	}
	if len(ids) > 0 {
		cuts = nil
		for _, id := range ids {
			c, ok := byID[id]
			if !ok {
				return nil, fmt.Errorf("unknown or repeated chapter %q", id)
			}
			cuts = append(cuts, c)
			delete(byID, id)
		}
	}
	var pos int64
	for i := range cuts {
		c := &cuts[i]
		c.Start, c.End = pos, pos+c.Out-c.In
		pos = c.End
	}
	return cuts, nil
}

// Only include names confirmed for this recording. For ambiguous overlaps the
// dialogue alone is preferable to attributing it to the wrong person.
func confirmedCaptionNames(ids []string, names map[string]identity) []string {
	var labels []string
	for _, id := range ids {
		n := names[id]
		if n.Name == "" || n.Suggested || n.Mixed {
			return nil
		}
		if !slices.Contains(labels, n.Name) {
			labels = append(labels, n.Name)
		}
	}
	return labels
}

type editCaption struct {
	start, end, cutStart, cutEnd int64 // sequence frames
	parts                        []captionPart
}

type captionPart struct {
	dialogue string
	names    []string
}

func (c editCaption) singleSpeaker() string {
	var speaker string
	for _, part := range c.parts {
		if len(part.names) != 1 || (speaker != "" && part.names[0] != speaker) {
			return ""
		}
		speaker = part.names[0]
	}
	return speaker
}

func orderedTranscript(t transcript) transcript {
	byStart := func(a, b word) int { return cmp.Compare(a.Start, b.Start) }
	if !slices.IsSortedFunc(t.Words, byStart) {
		t.Words = slices.Clone(t.Words)
		slices.SortStableFunc(t.Words, byStart)
	}
	return t
}

func wordsFrom(words []word, start int64) int {
	return sort.Search(len(words), func(i int) bool { return words[i].Start >= start })
}

func editCaptions(t transcript, cuts []chapterCut, rate editRate, names map[string]identity) []editCaption {
	return editCaptionsWithProof(t, cuts, rate, names, nil)
}

func editCaptionsWithProof(t transcript, cuts []chapterCut, rate editRate, names map[string]identity, corrected map[string]proofChapter) []editCaption {
	t = orderedTranscript(t)
	var lines []editCaption
	for _, cut := range cuts {
		// Group words after slicing. A cue crossing an edit must not transfer
		// words from an omitted or reordered chapter to its neighbour.
		first, end := wordsFrom(t.Words, cut.FromMS), wordsFrom(t.Words, cut.ToMS)
		part := t
		part.Words = t.Words[first:end]
		chapterStart := len(lines)
		for _, c := range corrected[cut.ID].captions(part, names) {
			if c.Text == "" {
				continue
			}
			line := editCaption{
				parts:    []captionPart{{dialogue: c.Text, names: confirmedCaptionNames(c.Speakers, names)}},
				cutStart: cut.Start, cutEnd: cut.End,
			}
			line.start = cut.Start + max(0, min(cut.Out-1, rate.frame(c.Start))-cut.In)
			line.end = min(cut.End, max(line.start+1, cut.Start+rate.frame(c.End)-cut.In))
			if n := len(lines); n > chapterStart {
				prev := &lines[n-1]
				if line.start == prev.start {
					prev.parts = append(prev.parts, line.parts...)
					prev.end = max(prev.end, line.end)
					continue
				}
				prev.end = min(prev.end, line.start)
			}
			lines = append(lines, line)
		}
	}
	return lines
}

func renderSRT(lines []editCaption, rate editRate, includeNames bool) []byte {
	var buf bytes.Buffer
	lead := rate.frame(100)
	tail := rate.frame(250)
	var previousEnd int64
	for i, c := range lines {
		start := max(c.cutStart, c.start-lead, previousEnd)
		end := min(c.cutEnd, c.end+tail)
		if i+1 < len(lines) && lines[i+1].cutStart == c.cutStart {
			// Divide a short pause between the current tail and the next lead.
			// Only cues on this SRT compete for the pause.
			if gap := lines[i+1].start - c.end; gap < tail+lead {
				end = min(end, c.end+(gap*tail+(tail+lead)/2)/(tail+lead))
			}
		}
		previousEnd = end
		from := strings.Replace(clockTime(rate.millis(start)), ".", ",", 1)
		to := strings.Replace(clockTime(rate.millis(end)), ".", ",", 1)
		fmt.Fprintf(&buf, "%d\n%s --> %s\n", i+1, from, to)
		for _, part := range c.parts {
			if includeNames && len(part.names) > 0 {
				// Newlines in a free-form name must not delimit an SRT entry.
				label := strings.Map(func(r rune) rune {
					if unicode.IsControl(r) {
						return ' '
					}
					return r
				}, strings.Join(part.names, "・"))
				buf.WriteString(label + "　")
			}
			buf.WriteString(part.dialogue)
			buf.WriteByte('\n')
		}
		buf.WriteByte('\n')
	}
	return buf.Bytes()
}

//go:embed premiere.xml.tmpl
var editXMLTemplate string

var editXML = template.Must(template.New("xmeml").Funcs(template.FuncMap{
	"escape": func(s string) string {
		var b strings.Builder
		xml.EscapeText(&b, []byte(s))
		return b.String()
	},
}).Parse(editXMLTemplate))

type editTrack struct {
	Type           string
	Index, Channel int
}

type xmlClip struct {
	chapterCut
	Index  int
	Track  editTrack
	Media  *editMedia
	Tracks []editTrack
}

func editSequenceXML(m editMedia, cuts []chapterCut) ([]byte, error) {
	tracks := []editTrack{{Type: "video", Index: 1}}
	for i := 1; i <= m.Channels; i++ {
		tracks = append(tracks, editTrack{Type: "audio", Index: i, Channel: i})
	}
	var data struct {
		Name     string
		Duration int64
		Media    editMedia
		Video    []xmlClip
		Audio    [][]xmlClip
		Cuts     []chapterCut
	}
	data.Name = strings.TrimSuffix(m.Name, filepath.Ext(m.Name)) + " - チャプター"
	data.Duration = cuts[len(cuts)-1].End
	data.Media, data.Cuts = m, cuts
	for _, tr := range tracks {
		clips := make([]xmlClip, len(cuts))
		for i, c := range cuts {
			clips[i] = xmlClip{c, i + 1, tr, &m, tracks}
		}
		if tr.Type == "video" {
			data.Video = clips
		} else {
			data.Audio = append(data.Audio, clips)
		}
	}
	var buf bytes.Buffer
	err := editXML.Execute(&buf, data)
	return buf.Bytes(), err
}

func saveEdit(dir string, timeline, captions []byte, tracks map[string][]byte) error {
	dir = filepath.Clean(dir)
	lock, err := lockOutput(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	staging, err := os.MkdirTemp(filepath.Dir(dir), ".premiere-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	if err := os.WriteFile(filepath.Join(staging, "captions.srt"), captions, 0644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(staging, "timeline.xml"), timeline, 0644); err != nil {
		return err
	}
	stagedTracks := filepath.Join(staging, speakerTracksDir)
	if err := os.Mkdir(stagedTracks, 0755); err != nil {
		return err
	}
	for name, srt := range tracks {
		if err := os.WriteFile(filepath.Join(stagedTracks, name), srt, 0644); err != nil {
			return err
		}
	}
	if old, err := os.ReadFile(filepath.Join(dir, "timeline.xml")); err == nil {
		if !bytes.Equal(old, timeline) {
			return fmt.Errorf("different timeline in %s; choose a new -out directory", dir)
		}
		return refreshEditCaptions(dir, staging)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// Linux rename(2) can also publish onto an existing empty directory.
	if err := syscall.Rename(staging, dir); err != nil {
		return fmt.Errorf("publish timeline to %s: %w", dir, err)
	}
	return nil
}

func premiereCommand(ctx context.Context, f *flag.FlagSet, args []string) error {
	out := f.String("out", "", "output directory for the timeline, combined captions and speaker SRTs")
	limit := f.Int("speaker-tracks", 10, "maximum dedicated speaker tracks, ranked within the selected chapters")
	transcriptPath := f.String("transcript", "", "override the transcript path stored in the chapter catalog")
	voices := f.String("voices", ".cieloli/voices", "local speaker label directory")
	if err := f.Parse(args); err != nil {
		return err
	}
	if *out == "" || f.NArg() < 1 {
		return errors.New("usage: premiere -out DIR CHAPTERS.json [C05 C12 ...]")
	}
	if *limit < 0 {
		return errors.New("-speaker-tracks must be zero or greater")
	}
	return exportPremiere(ctx, f.Arg(0), *transcriptPath, *out, *voices, *limit, f.Args()[1:])
}

func exportPremiere(ctx context.Context, chaptersPath, transcriptPath, out, voices string, limit int, ids []string) error {
	b, err := os.ReadFile(chaptersPath)
	if err != nil {
		return err
	}
	var book chapterCatalog
	if err := json.Unmarshal(b, &book); err != nil {
		return err
	}
	if book.Format != chapterFormat || !book.Complete {
		return errors.New("premiere requires a completed chapter catalog")
	}
	path := transcriptPath
	if path == "" {
		path = book.TranscriptPath
		if !filepath.IsAbs(path) {
			path = filepath.Join(filepath.Dir(chaptersPath), path)
		}
	}
	t, err := loadTranscript(path)
	if err != nil {
		return err
	}
	if !t.Complete || book.TranscriptID != t.ID || book.Source != t.Source {
		return errors.New("chapter catalog and completed transcript must refer to the same recording")
	}
	m, err := probeEditMedia(ctx, t.Source)
	if err != nil {
		return err
	}
	cuts, err := chapterCuts(t, book.Chapters, m, ids)
	if err != nil {
		return err
	}
	names, err := resolveNames(t, voices)
	if err != nil {
		return err
	}
	timeline, err := editSequenceXML(m, cuts)
	if err != nil {
		return err
	}
	proof, err := loadProof(filepath.Dir(chaptersPath), t, book)
	if err != nil {
		return err
	}
	lines := editCaptionsWithProof(t, cuts, m.Rate, names, proof.Chapters)
	tracks := speakerTracks(lines, limit, m.Rate)
	if err := saveEdit(out, timeline, renderSRT(lines, m.Rate, true), tracks); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "%d chapter clips, %d captions, %d speaker SRTs (including any remainder), %s: %s\n", len(cuts), len(lines), len(tracks), clockTime(m.Rate.millis(cuts[len(cuts)-1].End)), out)
	return nil
}
