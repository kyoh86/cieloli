package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"

	sherpa "github.com/k2-fsa/sherpa-onnx-go/v2/sherpa_onnx"
)

type diarizer struct {
	dir     string
	threads int
	legacy  *sherpa.OfflineSpeakerDiarization
	voices  *sherpa.SpeakerEmbeddingExtractor
}

func newDiarizer(dir, model string, threads int, clusterDistance float32) (*diarizer, error) {
	d := &diarizer{dir: dir, threads: threads}
	var cfg sherpa.OfflineSpeakerDiarizationConfig
	cfg.Embedding.Model = filepath.Join(dir, "embedding.onnx")
	cfg.Embedding.NumThreads = threads
	d.voices = sherpa.NewSpeakerEmbeddingExtractor(&cfg.Embedding)
	if d.voices == nil {
		return nil, errors.New("initialize WeSpeaker")
	}
	if model == sherpaModel {
		cfg.Segmentation.Pyannote.Model = filepath.Join(dir, "segmentation.onnx")
		cfg.Segmentation.NumThreads = threads
		cfg.Clustering.Threshold = clusterDistance
		d.legacy = sherpa.NewOfflineSpeakerDiarization(&cfg)
		if d.legacy == nil {
			d.close()
			return nil, errors.New("initialize sherpa-onnx diarizer")
		}
	}
	return d, nil
}

func (d *diarizer) close() {
	if d.legacy != nil {
		sherpa.DeleteOfflineSpeakerDiarization(d.legacy)
	}
	sherpa.DeleteSpeakerEmbeddingExtractor(d.voices)
}

type boundary struct {
	at    int64
	id    int
	delta int
}
type interval struct {
	start, end int64
	ids        []int
}

// Partition the timeline at every turn boundary. Keep simultaneous speakers together.
func intervals(events []boundary) []interval {
	sort.Slice(events, func(i, j int) bool { return events[i].at < events[j].at })
	active := map[int]int{}
	var result []interval
	var prev int64
	for _, e := range events {
		if e.at > prev && len(active) > 0 {
			var ids []int
			for id := range active {
				ids = append(ids, id)
			}
			slices.Sort(ids)
			result = append(result, interval{prev, e.at, ids})
		}
		active[e.id] += e.delta
		if active[e.id] == 0 {
			delete(active, e.id)
		}
		prev = e.at
	}
	return result
}

func soloVoiceAudio(samples []float32, parts []interval, id int) ([]float32, int64) {
	var clips []interval
	for _, p := range parts {
		if len(p.ids) == 1 && p.ids[0] == id && usableVoiceMS(p.end-p.start) > 0 {
			clips = append(clips, p)
		}
	}
	sort.SliceStable(clips, func(i, j int) bool { return clips[i].end-clips[i].start > clips[j].end-clips[j].start })
	var audio []float32
	var start int64
	for _, c := range clips {
		a, b := min(int(c.start)*16, len(samples)), min(int(c.end)*16, len(samples))
		if b-a < sampleRate/2 {
			continue
		}
		if len(audio) == 0 {
			start = c.start
		}
		n := min(b-a, 8*sampleRate, 16*sampleRate-len(audio))
		audio = append(audio, samples[a:a+n]...)
		if len(audio) >= 16*sampleRate {
			break
		}
	}
	return audio, start
}

func voiceEmbedding(ex *sherpa.SpeakerEmbeddingExtractor, audio []float32) []float32 {
	if len(audio) < sampleRate {
		return nil
	}
	s := ex.CreateStream()
	defer sherpa.DeleteOnlineStream(s)
	s.AcceptWaveform(sampleRate, audio)
	s.InputFinished()
	if !ex.IsReady(s) {
		return nil
	}
	return ex.Compute(s)
}

func cosine(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return -1
	}
	var dot, aa, bb float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		aa += x * x
		bb += y * y
	}
	if aa == 0 || bb == 0 {
		return -1
	}
	return dot / math.Sqrt(aa*bb)
}

// Scores must clear both an absolute threshold and the runner-up. Values are
// prototype defaults for this embedding model, not calibrated probabilities.
func bestMatch(v []float32, refs []speaker, voices voiceResolution, person string, groups [][]string) (string, float64, bool) {
	scores := map[string]float64{}
	firstID := ""
	for _, ref := range refs {
		ref = voices.labels[ref.ID].referenceSample(ref)
		if len(ref.Vector) == 0 {
			continue
		}
		id := ref.ID
		// Only pool IDs when the incoming voice independently matches the
		// person's human references. Unknown voices still compete separately.
		n := voices.identity(id)
		if n.Mixed {
			continue
		}
		if person != "" && n.Name == person && !n.Suggested {
			if firstID == "" {
				firstID = id
			}
			id = firstID
		}
		s := cosine(v, ref.Vector)
		if prev, ok := scores[id]; !ok || s > prev {
			scores[id] = s
		}
	}
	id, best, _ := winningVoice(scores)
	if id == "" && person == "" && len(groups) > 0 {
		id, best = recoverSplitMatch(scores, groups)
		return id, best, id != ""
	}
	if n := voices.identity(id); person != "" && n.Name != "" && !n.Suggested && n.Name != person {
		return "", best, false
	}
	return id, best, false
}

func winningVoice(scores map[string]float64) (string, float64, float64) {
	best, second := -1.0, -1.0
	id := ""
	for name, s := range scores {
		if s > best {
			id, best, second = name, s, best
		} else if s > second {
			second = s
		}
	}
	if best < 0.55 || best-second < 0.08 {
		return "", best, second
	}
	return id, best, second
}

func (d *diarizer) segments(ctx context.Context, samples []float32) ([]interval, error) {
	if d.legacy == nil {
		return nemotronSegments(ctx, d.dir, samples, d.threads)
	}
	var events []boundary
	limit := (int64(len(samples)) + 15) / 16
	for _, s := range d.legacy.Process(samples) {
		a := max(int64(0), int64(math.Round(float64(s.Start)*1000)))
		b := min(limit, int64(math.Round(float64(s.End)*1000)))
		if a < b {
			events = append(events, boundary{a, s.Speaker, 1}, boundary{b, s.Speaker, -1})
		}
	}
	return intervals(events), nil
}

type blockVoice struct {
	local   int
	profile speaker
	cleanMS int64
}

func blockProfiles(ex *sherpa.SpeakerEmbeddingExtractor, samples []float32, parts []interval, offset int64) []blockVoice {
	first := map[int]int64{}
	var ids []int
	for _, p := range parts {
		for _, id := range p.ids {
			if _, ok := first[id]; !ok {
				ids = append(ids, id)
				first[id] = p.start
			}
		}
	}
	var profiles []blockVoice
	for _, id := range ids {
		audio, sample := soloVoiceAudio(samples, parts, id)
		v := voiceEmbedding(ex, audio)
		if len(v) == 0 {
			sample = first[id]
		}
		b := blockVoice{local: id, profile: speaker{Sample: offset + sample, Vector: v}, cleanMS: int64(len(audio)) * 1000 / sampleRate}
		profiles = append(profiles, b)
	}
	return profiles
}

func matchBlockProfiles(profiles []blockVoice, t *transcript, voices voiceResolution, groups [][]string) map[int]string {
	type match struct {
		blockVoice
		person, id string
		score      float64
		recovered  bool
	}
	matches := make([]match, len(profiles))
	votes := map[string]int{}
	for i, b := range profiles {
		m := &matches[i]
		m.blockVoice = b
		if c := matchVoice(b.profile.Vector, voices.references); c.strong {
			m.person = c.name
			votes[c.name]++
		}
	}
	groupOf := make(map[string]string)
	for _, group := range groups {
		for _, id := range group {
			groupOf[id] = group[0]
		}
	}
	claims := make(map[string]int)
	for i := range matches {
		m := &matches[i]
		if m.person != "" && votes[m.person] > 1 {
			// Keep the diarizer's distinct voices independently reviewable.
			continue
		}
		var eligibleGroups [][]string
		if m.cleanMS >= minGroupSampleMS && len(m.profile.Vector) > 0 {
			eligibleGroups = groups
		}
		m.id, m.score, m.recovered = bestMatch(m.profile.Vector, t.Speakers, voices, m.person, eligibleGroups)
		if group := groupOf[m.id]; group != "" {
			claims[group]++
		}
	}
	// Two different local speakers cannot claim the same global label in one block.
	sort.SliceStable(matches, func(i, j int) bool { return matches[i].score > matches[j].score })
	claimed := map[string]bool{}
	labels := map[int]string{}
	for _, m := range matches {
		if m.id == "" || claimed[m.id] || (m.recovered && claims[groupOf[m.id]] > 1) {
			m.id = fmt.Sprintf("S%02d", len(t.Speakers)+1)
			m.profile.ID = m.id
			t.Speakers = append(t.Speakers, m.profile)
		}
		claimed[m.id] = true
		labels[m.local] = m.id
	}
	return labels
}

func attributeSpeakers(ex *sherpa.SpeakerEmbeddingExtractor, samples []float32, parts []interval, t *transcript, offset int64, voices voiceResolution) []span {
	profiles := blockProfiles(ex, samples, parts, offset)
	groups := speakerGroups(*t, voices, automaticGroupSimilarity)
	labels := matchBlockProfiles(profiles, t, voices, groups)
	var activity []span
	for _, p := range parts {
		s := span{Start: offset + p.start, End: offset + p.end}
		for _, id := range p.ids {
			s.Speakers = append(s.Speakers, labels[id])
		}
		slices.Sort(s.Speakers)
		activity = append(activity, s)
	}
	return activity
}

func alignWords(words []word, activity []span, offset, limit int64) {
	for i := range words {
		w := &words[i]
		w.Start = offset + min(w.Start, limit)
		w.End = offset + min(w.End, limit)
		start := sort.Search(len(activity), func(j int) bool { return activity[j].End > w.Start })
		var longest int64
		for _, a := range activity[start:] {
			if a.Start >= max(w.End, w.Start+1) {
				break
			}
			length := min(a.End, max(w.End, w.Start+1)) - max(a.Start, w.Start)
			if length > longest {
				longest = length
				w.Speakers = a.Speakers
			}
		}
	}
}

type labelState struct {
	Name  string `json:"name"`
	Mixed bool   `json:"mixed,omitempty"`
}

func (s labelState) validChange(remember bool, previous *labelState) bool {
	if s.Name != "" {
		return !s.Mixed
	}
	return !remember && (s.Mixed || previous != nil && previous.Mixed)
}

type annotation struct {
	labelState
	Recording   string           `json:"recording"`
	Speaker     string           `json:"speaker"`
	Model       string           `json:"model"`
	Vector      []float32        `json:"embedding,omitempty"`
	MediaID     string           `json:"media_id,omitempty"`
	Sample      int64            `json:"sample_ms,omitempty"`
	LocalVector []float32        `json:"media_embedding,omitempty"`
	Match       *matchEvidence   `json:"match,omitempty"`
	Separated   *separatedSample `json:"separated_sample,omitempty"`
}

// A reviewed separated voice replaces the original ID profile as a reference.
func (a annotation) referenceSample(original speaker) speaker {
	if a.Separated != nil {
		original.Sample, original.Vector = a.Sample, a.Vector
		if len(original.Vector) == 0 {
			original.Vector = a.LocalVector
		}
	}
	return original
}

type reviewedSample struct {
	selection separatedSample
	profile   speaker
}

func (a annotation) isManualReference() bool {
	return a.Name != "" && !a.Mixed && a.Match == nil
}

// A local-only sample can identify the person in another analysis of this same video.
func (a *annotation) identifySample(src source, s speaker) {
	if !a.isManualReference() || len(s.Vector) == 0 || src.Path == "" {
		return
	}
	a.MediaID = mediaID(src.Path, src.Bytes, src.Modified)
	a.Sample = s.Sample
	if len(a.Vector) == 0 {
		a.LocalVector = s.Vector
	}
}

// Older manual labels only kept an embedding if it was shared across videos.
func indexPreviousSamples(t transcript, store string) error {
	lock, err := lockLabelStore(t, store)
	if err != nil {
		return err
	}
	defer lock.Close()
	for _, s := range t.Speakers {
		path := filepath.Join(store, filepath.Base(t.ID)+"-"+filepath.Base(s.ID)+".json")
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		var a annotation
		if err := json.Unmarshal(data, &a); err != nil {
			return err
		}
		if a.MediaID != "" || a.Recording != t.ID || a.Speaker != s.ID || a.Model != t.EmbeddingModel {
			continue
		}
		a.identifySample(t.Source, s)
		if a.MediaID != "" {
			if err := saveJSON(path, a); err != nil {
				return err
			}
		}
	}
	return nil
}

func label(t transcript, store, id, name string, remember bool) error {
	return saveLabel(t, store, id, labelState{Name: name}, remember, nil)
}

var errNoVoiceSample = errors.New("no clean voice sample")
var errLabelChanged = errors.New("label changed since review")

// A browser may still show an older label after a CLI edit or another tab's save.
func saveLabel(t transcript, store, id string, state labelState, remember bool, previous *labelState) error {
	return saveReviewedLabel(t, store, id, state, remember, previous, nil)
}

func saveReviewedLabel(t transcript, store, id string, state labelState, remember bool, previous *labelState, sample *reviewedSample) error {
	lock, err := lockLabelStore(t, store)
	if err != nil {
		return err
	}
	defer lock.Close()
	return writeLabel(t, store, id, state, remember, previous, nil, sample)
}

func lockLabelStore(t transcript, store string) (*os.File, error) {
	return lockOutput(filepath.Join(store, filepath.Base(t.ID)+".labels"))
}

// The caller holds the recording lock. Keep the per-ID comparison atomic with older clients too.
func writeLabel(t transcript, store, id string, state labelState, remember bool, previous *labelState, evidence *matchEvidence, sample *reviewedSample) error {
	if !state.validChange(remember, previous) || evidence != nil && state.Name == "" {
		return errors.New("invalid speaker label state")
	}
	for _, s := range t.Speakers {
		if s.ID != id {
			continue
		}
		a := annotation{labelState: state, Recording: t.ID, Speaker: id, Model: t.EmbeddingModel, Match: evidence}
		// Use internally generated IDs for the key; display names never become path components.
		path := filepath.Join(store, filepath.Base(t.ID)+"-"+filepath.Base(id)+".json")
		lock, err := lockOutput(path)
		if err != nil {
			return err
		}
		defer lock.Close()
		var old annotation
		data, err := os.ReadFile(path)
		if err == nil {
			if err := json.Unmarshal(data, &old); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if previous != nil && old.labelState != *previous {
			return errLabelChanged
		}
		if sample != nil {
			if old.Mixed || !a.isManualReference() || len(sample.profile.Vector) == 0 {
				return errors.New("この分離音を見本に登録できません")
			}
			a.Separated, s = &sample.selection, sample.profile
		} else if old.Separated != nil && a.isManualReference() && a.Name == old.Name {
			a.Separated, s = old.Separated, old.referenceSample(s)
		}
		if remember {
			if len(s.Vector) == 0 {
				return fmt.Errorf("%s: %w; omit -remember to label this recording", id, errNoVoiceSample)
			}
			a.Vector = s.Vector
		}
		a.identifySample(t.Source, s)
		if state == (labelState{}) {
			return os.Remove(path)
		}
		return saveJSON(path, a)
	}
	return fmt.Errorf("unknown speaker %s", id)
}

type identity struct {
	Name      string
	Suggested bool
	Mixed     bool
	Group     string `json:",omitempty"`
}

func resolveNames(t transcript, store string) (map[string]identity, error) {
	voices, err := resolveVoices(t, store)
	if err != nil {
		return nil, err
	}
	result := make(map[string]identity, len(voices.labels)+len(voices.candidates))
	for _, s := range t.Speakers {
		if n := voices.identity(s.ID); n != (identity{}) {
			result[s.ID] = n
		}
	}
	for _, group := range speakerGroups(t, voices, automaticGroupSimilarity) {
		for _, id := range group {
			n := result[id]
			n.Group = group[0]
			result[id] = n
		}
	}
	return result, nil
}
