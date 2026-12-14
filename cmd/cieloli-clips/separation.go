package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
)

type separatedSample struct {
	Turn    int `json:"turn_index"`
	Channel int `json:"channel"` // 1 or 2. Channel order only applies to this turn.
}

type separatedTrack struct {
	CanRegister bool   `json:"can_register"`
	WAV         []byte `json:"wav"`
	Suggestion  string `json:"suggestion,omitempty"`
	vector      []float32
}

type separatedTurn struct {
	timeRange
	Tracks [2]separatedTrack `json:"tracks"`
}

func canSeparate(s span) bool {
	return len(s.Speakers) == 2 && s.Speakers[0] != s.Speakers[1] && s.End-s.Start >= 1000
}

// Keep only the last decoded pair. Playing A and B and saving the chosen voice
// all use the same inference. Changing names never caches an old suggestion.
type reviewSeparator struct {
	dir      string
	gate     chan struct{}
	lastTurn int
	last     separatedTurn
}

func newReviewSeparator() *reviewSeparator {
	root := os.Getenv("CIELOLI_RUNTIME")
	if root == "" {
		root = ".cieloli/runtime"
	}
	if filepath.Base(filepath.Clean(root)) == "cuda13" {
		if _, err := os.Stat(filepath.Join(root, "separation", "separate")); errors.Is(err, os.ErrNotExist) {
			root = filepath.Dir(filepath.Clean(root))
		}
	}
	return &reviewSeparator{dir: root, gate: make(chan struct{}, 1), lastTurn: -1}
}

func (s *reviewSeparator) run(ctx context.Context, t transcript, index int) (separatedTurn, error) {
	if index < 0 || index >= len(t.Turns) || !canSeparate(t.Turns[index]) {
		return separatedTurn{}, errors.New("2人の声が1秒以上重なった区間を選んでください")
	}
	select {
	case s.gate <- struct{}{}:
		defer func() { <-s.gate }()
	case <-ctx.Done():
		return separatedTurn{}, ctx.Err()
	}
	if s.lastTurn == index {
		return s.last, nil
	}
	dir := filepath.Join(s.dir, "separation")
	bin := filepath.Join(dir, "separate")
	if _, err := os.Stat(bin); err != nil {
		return separatedTurn{}, fmt.Errorf("分離モデルを準備してください（cmd/cieloli-clips/setup-linux.sh --add-separation）: %w", err)
	}
	turn := t.Turns[index]
	result := separatedTurn{timeRange: timeRange{turn.Start, min(turn.Start+8000, turn.End)}}
	pcm, err := readAudio(ctx, t.Source.Path, result.Start, result.End-result.Start)
	if err != nil {
		return separatedTurn{}, err
	}
	if int64(len(pcm)) != (result.End-result.Start)*16 {
		return separatedTurn{}, errors.New("対象区間の音声が不足しています")
	}
	var input bytes.Buffer
	if err = binary.Write(&input, binary.LittleEndian, pcm); err != nil {
		return separatedTurn{}, err
	}
	cmd := exec.CommandContext(ctx, bin, filepath.Join(dir, "separator.onnx"), strconv.Itoa(len(pcm)))
	cmd.Stdin = &input
	data, err := cmd.Output()
	if err != nil {
		return separatedTurn{}, fmt.Errorf("音源分離に失敗しました: %w", err)
	}
	if len(data) != 8*len(pcm) {
		return separatedTurn{}, errors.New("分離音の長さが一致しません")
	}
	var d *diarizer
	if t.EmbeddingModel == embeddingModel {
		if _, err = os.Stat(filepath.Join(s.dir, "embedding.onnx")); err != nil {
			return separatedTurn{}, err
		}
		d, err = newDiarizer(s.dir, nemotronModel, 2, 0)
		if err != nil {
			return separatedTurn{}, err
		}
		defer d.close()
	}
	r := bytes.NewReader(data)
	for i := range result.Tracks {
		if err = binary.Read(r, binary.LittleEndian, pcm); err != nil {
			return separatedTurn{}, err
		}
		result.Tracks[i].WAV = monoWAV(pcm)
		if d != nil {
			result.Tracks[i].vector = voiceEmbedding(d.voices, pcm)
			result.Tracks[i].CanRegister = len(result.Tracks[i].vector) > 0
		}
	}
	s.lastTurn, s.last = index, result
	return result, nil
}

func monoWAV(samples []float32) []byte {
	const bytesPerSample = 2
	size := uint32(len(samples) * bytesPerSample)
	data := make([]byte, 44+size)
	copy(data, "RIFF")
	binary.LittleEndian.PutUint32(data[4:], 36+size)
	copy(data[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(data[16:], 16)
	binary.LittleEndian.PutUint16(data[20:], 1)
	binary.LittleEndian.PutUint16(data[22:], 1)
	binary.LittleEndian.PutUint32(data[24:], sampleRate)
	binary.LittleEndian.PutUint32(data[28:], sampleRate*bytesPerSample)
	binary.LittleEndian.PutUint16(data[32:], bytesPerSample)
	binary.LittleEndian.PutUint16(data[34:], 16)
	copy(data[36:], "data")
	binary.LittleEndian.PutUint32(data[40:], size)
	for i, x := range samples {
		v := max(-1, min(1, float64(x)))
		binary.LittleEndian.PutUint16(data[44+i*2:], uint16(int16(math.Round(v*32767))))
	}
	return data
}
