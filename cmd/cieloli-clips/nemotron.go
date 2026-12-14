package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	sherpaModel     = "sherpa"
	nemotronModel   = "nemotron-3"
	nemotronWeights = "Nemotron-3-Diarization.q8_0.gguf"
)

// Match the device selected for the actual model, even if ggml has merely
// discovered a GPU and subsequently fallen back to CPU during initialization.
var nemotronCUDA = regexp.MustCompile(`(?m)^nemotron3_diar: [^\n]+, (CUDA[0-9]+)$`)

func nemotronSegments(ctx context.Context, dir string, samples []float32, threads int) ([]interval, error) {
	if len(samples) < sampleRate/100 { // The offline model masks incomplete 10 ms frames.
		return nil, nil
	}
	var pcm, log bytes.Buffer
	if err := binary.Write(&pcm, binary.LittleEndian, samples); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, filepath.Join(dir, "nemotron-diarize"), filepath.Join(dir, "crispasr"),
		filepath.Join(dir, nemotronWeights), strconv.Itoa(len(samples)), strconv.Itoa(threads))
	cmd.Stdin, cmd.Stderr = &pcm, &log
	frames, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("Nemotron diarization: %w\n%s", err, strings.TrimSpace(log.String()))
	}
	device := nemotronCUDA.FindStringSubmatch(log.String())
	if device == nil {
		return nil, fmt.Errorf("Nemotron did not select CUDA:\n%s", strings.TrimSpace(log.String()))
	}
	if expected := len(samples) / (sampleRate / 100); len(frames) != expected {
		return nil, fmt.Errorf("Nemotron returned %d frames for %d expected frames", len(frames), expected)
	}
	fmt.Fprintf(os.Stderr, "Nemotron-3 Diarization on %s\n", device[1])
	return speakerFrames(frames), nil
}

func speakerFrames(frames []byte) []interval {
	var parts []interval
	for start := 0; start < len(frames); {
		mask := frames[start]
		end := start + 1
		for end < len(frames) && frames[end] == mask {
			end++
		}
		if mask != 0 {
			p := interval{start: int64(start) * 10, end: int64(end) * 10}
			for id := 0; id < 8; id++ {
				if mask&(1<<id) != 0 {
					p.ids = append(p.ids, id)
				}
			}
			parts = append(parts, p)
		}
		start = end
	}
	return parts
}
