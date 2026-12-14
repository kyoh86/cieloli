package main

import "slices"

type auditPeer struct {
	ID    string  `json:"id"`
	Name  string  `json:"name"`
	Score float64 `json:"score"`
}

type labelAudit struct {
	Same        *auditPeer `json:"same,omitempty"`
	Other       *auditPeer `json:"other,omitempty"`
	Distant     bool       `json:"distant,omitempty"`
	OverlapID   string     `json:"overlap_id,omitempty"`
	OverlapTurn int        `json:"overlap_turn,omitempty"`
}

// Compare against other human decisions in this recording. An automatic name
// (or the very ID being checked) must never corroborate a label.
func auditLabels(t transcript, voices voiceResolution) map[string]*labelAudit {
	result := make(map[string]*labelAudit)
	for _, s := range t.Speakers {
		n := voices.identity(s.ID)
		if n.Name == "" || n.Mixed || n.Suggested {
			continue
		}
		a := &labelAudit{}
		result[s.ID] = a
		var other *auditPeer
		peers := 0
		for _, ref := range voices.references {
			if ref.recording != t.ID || ref.id == s.ID || len(s.Vector) == 0 || len(ref.vector) != len(s.Vector) {
				continue
			}
			score := cosine(s.Vector, ref.vector)
			if ref.name == n.Name {
				peers++
				if a.Same == nil || score > a.Same.Score {
					a.Same = &auditPeer{ref.id, ref.name, score}
				}
			} else if other == nil || score > other.Score {
				other = &auditPeer{ref.id, ref.name, score}
			}
		}
		a.Distant = peers >= 2 && a.Same.Score < 0.55
		if other != nil && other.Score >= 0.80 && (a.Same == nil || other.Score-a.Same.Score >= 0.08) {
			a.Other = other
		}
	}
	// Show the longest concrete instance, so the reviewer can inspect both IDs
	// at the exact same moment. Ignore sub-half-second boundary noise.
	for i, turn := range t.Turns {
		if len(turn.Speakers) < 2 || turn.End-turn.Start < 500 {
			continue
		}
		for _, id := range turn.Speakers {
			a := result[id]
			if a == nil {
				continue
			}
			if a.OverlapID != "" {
				prev := t.Turns[a.OverlapTurn]
				if prev.End-prev.Start >= turn.End-turn.Start {
					continue
				}
			}
			name := voices.identity(id).Name
			for _, peer := range turn.Speakers {
				if id != peer && result[peer] != nil && voices.identity(peer).Name == name {
					a.OverlapID, a.OverlapTurn = peer, i
					break
				}
			}
		}
	}
	return result
}

type auditTurn struct {
	voiceExcerpt
	Index int `json:"turn_index"`
}

func auditTurns(t transcript, id string) []auditTurn {
	turns := []auditTurn{}
	ends := reviewWordEnds(t.Words)
	for i, turn := range t.Turns {
		if turn.End <= turn.Start || !slices.Contains(turn.Speakers, id) {
			continue
		}
		e := voiceExcerpt{timeRange: timeRange{turn.Start, turn.End}, Overlap: len(turn.Speakers) > 1, Speakers: turn.Speakers}
		e.Text = excerptText(t, ends, id, e.timeRange)
		turns = append(turns, auditTurn{e, i})
	}
	return turns
}
