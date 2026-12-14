package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Scores are cosine similarities, not probabilities. Store the human references
// behind a batch decision so it can be audited and never becomes a new seed.
type voiceSupport struct {
	ID        string  `json:"id"`
	Recording string  `json:"recording,omitempty"`
	Score     float64 `json:"score"`
}

type matchEvidence struct {
	Supports [2]voiceSupport `json:"supports"`
	RunnerUp float64         `json:"runner_up"`
}

type voiceCandidate struct {
	name  string
	score float64
	matchEvidence
	strong bool
}

type voiceResolution struct {
	labels     map[string]annotation
	candidates map[string]voiceCandidate
	references []voiceReference
}

type voiceReference struct {
	name, recording, id string
	vector              []float32
}

func (res voiceResolution) identity(id string) identity {
	a, ok := res.labels[id]
	if a.Mixed {
		return identity{Mixed: true}
	}
	if ok && a.Match == nil {
		return identity{Name: a.Name}
	}
	if c, ok := res.candidates[id]; ok {
		return identity{Name: c.name, Suggested: !c.strong}
	}
	return identity{}
}

func resolveVoices(t transcript, store string) (voiceResolution, error) {
	res := voiceResolution{labels: map[string]annotation{}, candidates: map[string]voiceCandidate{}}
	entries, err := os.ReadDir(store)
	if errors.Is(err, os.ErrNotExist) {
		return res, nil
	}
	if err != nil {
		return res, err
	}
	media := mediaID(t.Source.Path, t.Source.Bytes, t.Source.Modified)
	var other []annotation
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		path := filepath.Join(store, e.Name())
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue // A label may have been cleared just after ReadDir.
		}
		if err != nil {
			return res, err
		}
		var a annotation
		if err := json.Unmarshal(data, &a); err != nil {
			return res, fmt.Errorf("%s: %w", path, err)
		}
		if a.Recording == t.ID {
			res.labels[a.Speaker] = a
		} else if a.isManualReference() && a.Model == t.EmbeddingModel && a.Recording != "" && a.Speaker != "" {
			if len(a.Vector) == 0 && media != "" && a.MediaID == media {
				a.Vector = a.LocalVector
			}
			if len(a.Vector) > 0 {
				other = append(other, a)
			}
		}
	}
	// Repeated analyses of one excerpt provide only one vote. Prefer the
	// current run's reference so the review player can still open it locally.
	type sampleKey struct {
		media, name string
		at          int64
	}
	samples := make(map[sampleKey]string)
	for _, s := range t.Speakers {
		a := res.labels[s.ID]
		s = a.referenceSample(s)
		if a.isManualReference() && len(s.Vector) > 0 {
			key := sampleKey{media, a.Name, s.Sample}
			if a.Separated != nil && media != "" && samples[key] != "" {
				continue
			}
			res.references = append(res.references, voiceReference{a.Name, t.ID, s.ID, s.Vector})
			samples[key] = t.ID
		}
	}
	for _, a := range other {
		key := sampleKey{a.MediaID, a.Name, a.Sample}
		if a.MediaID != "" {
			if run := samples[key]; run != "" && (run != a.Recording || a.Separated != nil) {
				continue
			}
			samples[key] = a.Recording
		}
		res.references = append(res.references, voiceReference{a.Name, a.Recording, a.Speaker, a.Vector})
	}
	if len(res.references) == 0 {
		return res, nil
	}
	overlaps := make(map[string]map[string]bool)
	addOverlap := func(ids []string) {
		if len(ids) < 2 {
			return
		}
		for _, a := range ids {
			if overlaps[a] == nil {
				overlaps[a] = make(map[string]bool)
			}
			for _, b := range ids {
				if a != b {
					overlaps[a][b] = true
				}
			}
		}
	}
	for _, turn := range t.Turns {
		if turn.End > turn.Start {
			addOverlap(turn.Speakers)
		}
	}
	for _, w := range t.Words {
		if w.End > w.Start {
			addOverlap(w.Speakers)
		}
	}
	for _, s := range t.Speakers {
		if a, ok := res.labels[s.ID]; (ok && (a.Mixed || a.Match == nil)) || len(s.Vector) == 0 {
			continue
		}
		c := matchVoice(s.Vector, res.references)
		if c.name == "" {
			continue
		}
		// Veto the winning name; promoting a weaker runner-up would mask the conflict.
		for other := range overlaps[s.ID] {
			if a := res.labels[other]; a.isManualReference() && a.Name == c.name {
				c.name = ""
				break
			}
		}
		if c.name != "" {
			res.candidates[s.ID] = c
		}
	}
	// Two otherwise eligible IDs must not be confirmed as one person if they
	// speak together. Mark both using the original, immutable candidate set.
	blocked := make(map[string]bool)
	for id, c := range res.candidates {
		if !c.strong {
			continue
		}
		for other := range overlaps[id] {
			o := res.candidates[other]
			if o.strong && o.name == c.name {
				blocked[id], blocked[other] = true, true
			}
		}
	}
	for id := range blocked {
		c := res.candidates[id]
		c.strong = false
		res.candidates[id] = c
	}
	return res, nil
}

func matchVoice(vector []float32, refs []voiceReference) voiceCandidate {
	scores := make(map[string]float64)
	support := make(map[string][2]voiceSupport)
	for _, ref := range refs {
		score := cosine(vector, ref.vector)
		if top, ok := scores[ref.name]; !ok || score > top {
			scores[ref.name] = score
		}
		if ref.id == "" || ref.recording == "" || score <= 0 {
			continue
		}
		pair := support[ref.name]
		sample := voiceSupport{ID: ref.id, Recording: ref.recording, Score: score}
		if pair[0].ID == ref.id && pair[0].Recording == ref.recording {
			if score > pair[0].Score {
				pair[0] = sample
			}
		} else if score > pair[0].Score {
			pair[1], pair[0] = pair[0], sample
		} else if score > pair[1].Score {
			pair[1] = sample
		}
		support[ref.name] = pair
	}
	name, score, other := winningVoice(scores)
	pair := support[name]
	return voiceCandidate{name, score, matchEvidence{pair, other},
		name != "" && pair[0].Score >= 0.82 && pair[1].Score >= 0.80 && pair[0].Score-other >= 0.15}
}

func matchSpeakers(t transcript, store string, apply bool) error {
	if apply {
		lock, err := lockLabelStore(t, store)
		if err != nil {
			return err
		}
		defer lock.Close()
	}
	res, err := resolveVoices(t, store)
	if err != nil {
		return err
	}
	strong, review := 0, 0
	for _, sp := range t.Speakers {
		a := res.labels[sp.ID]
		if a.Mixed {
			continue
		}
		c := res.candidates[sp.ID]
		if !c.strong {
			if c.name != "" {
				review++
			}
			if apply && a.Match != nil {
				// Manual decisions for this recording take the same recording lock.
				if err := os.Remove(filepath.Join(store, filepath.Base(t.ID)+"-"+filepath.Base(sp.ID)+".json")); err != nil {
					return err
				}
			}
			continue
		}
		if a.Match != nil && a.Name == c.name && *a.Match == c.matchEvidence {
			continue
		}
		status := "一括確定候補"
		if apply {
			err := writeLabel(t, store, sp.ID, labelState{Name: c.name}, false, &a.labelState, &c.matchEvidence, nil)
			if errors.Is(err, errLabelChanged) {
				continue
			}
			if err != nil {
				return err
			}
			status = "確定"
		}
		strong++
		fmt.Printf("%s\t%s\t%s\t%s/%s %.3f / %s/%s %.3f\n", status, sp.ID, c.name, c.Supports[0].Recording, c.Supports[0].ID, c.Supports[0].Score, c.Supports[1].Recording, c.Supports[1].ID, c.Supports[1].Score)
	}
	fmt.Printf("一括確定対象 %d 件、試聴候補 %d 件\n", strong, review)
	return nil
}
