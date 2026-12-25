package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	sherpa "github.com/k2-fsa/sherpa-onnx-go/v2/sherpa_onnx"
)

// Keep PCM, ASR activations and the diarizer's clustering matrix bounded on long VODs.
const blockMS int64 = 5 * 60 * 1000
const sampleRate = 16000

func audioDecodeArgs(path string, start, length int64) []string {
	seconds := func(ms int64) string { return fmt.Sprintf("%d.%03d", ms/1000, ms%1000) }
	args := []string{"-nostdin", "-v", "error", "-ss", seconds(start), "-i", path, "-t", seconds(length), "-map", "0:a:0", "-ac", "1", "-ar", "16000"}
	if strings.EqualFold(filepath.Ext(path), ".mka") {
		// Matroska timestamps can leave a short gap after seeking into Opus.
		// Align PCM to the requested interval so a short block only signals EOF.
		args = append(args, "-af", "aresample=16000:async=1:first_pts=0")
	}
	return args
}

func readAudio(ctx context.Context, path string, start, length int64) ([]float32, error) {
	cmd := exec.CommandContext(ctx, "ffmpeg", append(audioDecodeArgs(path, start, length), "-f", "s16le", "pipe:1")...)
	cmd.Stderr = os.Stderr
	raw, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("decode audio: %w", err)
	}
	samples := make([]float32, len(raw)/2)
	for i := range samples {
		samples[i] = float32(int16(binary.LittleEndian.Uint16(raw[i*2:]))) / 32768
	}
	return samples, nil
}

func transcribe(ctx context.Context, runtimeDir, modelFile, tmp string, samples []float32, lang string, threads int) ([]word, error) {
	return transcribeAt(ctx, runtimeDir, modelFile, tmp, samples, lang, threads, 0)
}

// origin is for diagnostics only. Returned word times are relative to samples.
func transcribeAt(ctx context.Context, runtimeDir, modelFile, tmp string, samples []float32, lang string, threads int, origin int64) ([]word, error) {
	words, err := transcribeOnce(ctx, runtimeDir, modelFile, tmp, samples, lang, threads, "verbatim")
	if !errors.Is(err, errWordTiming) {
		return words, err
	}
	if len(samples) < 10*sampleRate {
		end := origin + (int64(len(samples))+15)/16
		interval := clockTime(origin) + "–" + clockTime(end)
		short := len(samples) < 4*sampleRate
		// VAD padding can join adjacent utterances within this slice. At the
		// smallest size, try alternate decoders as well: greedy decoding can
		// repeat a short phrase far more times than there are CTC frames.
		type retry struct {
			label, mode string
			args        []string
		}
		padded := retry{"発話の前後を最大500msずつ含めて", "verbatim", []string{"--vad-speech-pad-ms", "500"}}
		attempts := []retry{padded}
		if short {
			attempts = []retry{
				{"clean モードで", "clean", nil},
				padded,
				{"ビームサーチ（幅3）で", "verbatim", []string{"--beam-size", "3"}},
			}
		}
		for _, a := range attempts {
			fmt.Fprintf(os.Stderr, "%s: %s再認識します\n", interval, a.label)
			result, retryErr := transcribeOnce(ctx, runtimeDir, modelFile, tmp, samples, lang, threads, a.mode, a.args...)
			if retryErr != nil {
				if !errors.Is(retryErr, errWordTiming) {
					return nil, fmt.Errorf("%s: %s再認識に失敗: %w", interval, a.label, retryErr)
				}
				err = retryErr
				continue
			}
			if len(result) > 0 {
				return result, nil
			}
		}
		if short {
			// Even beam search can loop on rhythmic sounds. Make one last
			// cut, with at least a second of audio on each side. Neither
			// half restarts the retry chain.
			if len(samples) >= 2*sampleRate {
				result, splitErr := transcribeSplit(samples, func(part []float32, _ int64) ([]word, error) {
					return transcribeOnce(ctx, runtimeDir, modelFile, tmp, part, lang, threads, "verbatim")
				})
				if splitErr != nil {
					return nil, fmt.Errorf("%s: 最終分割での再認識に失敗: %w", interval, splitErr)
				}
				if len(result) > 0 {
					return result, nil
				}
			}
			return nil, fmt.Errorf("%s: 発話を復元できませんでした: %w", interval, err)
		}
	}
	return transcribeSplit(samples, func(part []float32, offset int64) ([]word, error) {
		return transcribeAt(ctx, runtimeDir, modelFile, tmp, part, lang, threads, origin+offset)
	})
}

// Cut on a quiet 20 ms frame near the middle. Keep all source samples and
// at least one second per side. The callback receives a relative offset in ms.
func transcribeSplit(samples []float32, decode func([]float32, int64) ([]word, error)) ([]word, error) {
	mid := len(samples) / 2
	frame := sampleRate / 50
	split := max(sampleRate, mid/frame*frame-sampleRate)
	last := min(len(samples)-sampleRate, mid+sampleRate)
	var lowest float64 = -1
	for i := split; i <= last; i += frame {
		var energy float64
		for _, s := range samples[i : i+frame] {
			energy += float64(s) * float64(s)
		}
		if lowest < 0 || energy < lowest {
			lowest, split = energy, i
		}
	}
	fmt.Fprintf(os.Stderr, "retrying word alignment in shorter audio spans (%.1fs + %.1fs)\n", float64(split)/sampleRate, float64(len(samples)-split)/sampleRate)
	left, err := decode(samples[:split], 0)
	if err != nil {
		return nil, err
	}
	offset := int64(split) * 1000 / sampleRate
	right, err := decode(samples[split:], offset)
	if err != nil {
		return nil, err
	}
	// VAD can round the last frame past the end of the left slice.
	for i := range left {
		left[i].Start = min(left[i].Start, offset)
		left[i].End = min(left[i].End, offset)
	}
	for i := range right {
		right[i].Start += offset
		right[i].End += offset
	}
	return append(left, right...), nil
}

var errWordTiming = errors.New("CrispASR word alignment failed")

func transcribeOnce(ctx context.Context, runtimeDir, modelFile, tmp string, samples []float32, lang string, threads int, mode string, options ...string) ([]word, error) {
	wav := filepath.Join(tmp, "input.wav")
	audio := sherpa.GeneratedAudio{SampleRate: sampleRate, Samples: samples}
	if !audio.Save(wav) {
		return nil, errors.New("write ASR input wav")
	}
	base := filepath.Join(tmp, "asr")
	// A successful silent block produces no JSON. Never reuse the previous block's file.
	if err := os.Remove(base + ".json"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, filepath.Join(runtimeDir, "crispasr", "crispasr"),
		"--backend", "cohere_v2", "-m", filepath.Join(runtimeDir, modelFile), "--transcript-mode", mode,
		"--vad", "-vm", filepath.Join(runtimeDir, "silero.bin"), "--strict-pipeline",
		"-l", lang, "-t", strconv.Itoa(threads), "-f", wav, "-ojf", "-of", base, "--require-word-timestamps")
	cmd.Args = append(cmd.Args, options...)
	var log bytes.Buffer
	cmd.Stderr = &log
	if err := cmd.Run(); err != nil {
		lines := strings.TrimSpace(log.String())
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 31 && strings.Contains(lines, "word timestamps") {
			// The preceding VAD startup messages describe a different backend.
			// Keep the actual alignment diagnosis, including frame/label counts.
			if i := strings.LastIndex(lines, "word timestamps: "); i >= 0 {
				reason, _, _ := strings.Cut(lines[i+len("word timestamps: "):], "\n")
				return nil, fmt.Errorf("%w: %s", errWordTiming, reason)
			}
			return nil, errWordTiming
		}
		if len(lines) > 2000 {
			lines = lines[len(lines)-2000:]
		}
		return nil, fmt.Errorf("Cohere Transcribe 2 (%s): %w\n%s", modelFile, err, lines)
	}
	var result struct {
		Segments *[]struct {
			Text  string
			Words []struct {
				Text    string
				Offsets *struct{ From, To int64 }
			}
		} `json:"transcription"`
	}
	data, err := os.ReadFile(base + ".json")
	if errors.Is(err, os.ErrNotExist) && strings.Contains(log.String(), "crispasr: warning: no speech detected in '") {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	if result.Segments == nil {
		return nil, errors.New("CrispASR output missing transcription")
	}
	var words []word
	for _, seg := range *result.Segments {
		first := len(words)
		for _, w := range seg.Words {
			if w.Offsets == nil || w.Offsets.From < 0 || w.Offsets.To < w.Offsets.From {
				return nil, errors.New("invalid word timestamp from CrispASR")
			}
			if strings.TrimSpace(w.Text) != "" {
				words = append(words, word{span: span{Start: w.Offsets.From, End: w.Offsets.To}, Text: w.Text})
			}
		}
		if err := restoreASRText(seg.Text, words[first:]); err != nil {
			return nil, err
		}
	}
	return words, nil
}

func analyze(ctx context.Context, input, out, dir, store, lang, model, diarModel string, start, duration int64, threads int, clusterDistance float32) error {
	path, err := filepath.Abs(input)
	if err != nil {
		return err
	}
	stat, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !stat.Mode().IsRegular() {
		return errors.New("input must be a local media file")
	}
	out, err = filepath.Abs(out)
	if err != nil {
		return err
	}
	lock, err := lockOutput(out)
	if err != nil {
		return err
	}
	defer lock.Close()
	t, err := loadTranscript(out)
	isNew := errors.Is(err, os.ErrNotExist)
	if err != nil && !isNew {
		return err
	}
	_, cudaErr := os.Stat(filepath.Join(dir, "crispasr", "libggml-cuda.so"))
	if model == "auto" {
		model = t.ASRModel
		if isNew {
			model = "nano"
			if _, err := os.Stat(filepath.Join(dir, "cohere-transcribe-2-q4_k.gguf")); cudaErr == nil && err == nil {
				model = "2b"
			}
		}
	}
	var modelFile string
	switch model {
	case "nano":
		modelFile = "nano.gguf"
	case "2b":
		modelFile = "cohere-transcribe-2-q4_k.gguf"
	default:
		return fmt.Errorf("unknown -asr-model %q (choose nano or 2b)", model)
	}
	if diarModel == "auto" {
		diarModel = t.Diarizer
		if isNew {
			diarModel = sherpaModel
			if cudaErr == nil && clusterDistance == 0 {
				diarModel = nemotronModel
			}
		}
	}
	files := []string{"crispasr/crispasr", modelFile, "silero.bin", "embedding.onnx"}
	switch diarModel {
	case sherpaModel:
		files = append(files, "segmentation.onnx")
		if clusterDistance == 0 {
			clusterDistance = t.Source.ClusterDistance
			if clusterDistance == 0 {
				clusterDistance = 0.5
			}
		}
	case nemotronModel:
		if clusterDistance != 0 {
			return errors.New("-cluster-distance applies only to -diarizer sherpa")
		}
		files = append(files, "nemotron-diarize", nemotronWeights)
	default:
		return fmt.Errorf("unknown -diarizer %q (choose nemotron-3 or sherpa)", diarModel)
	}
	src := source{Path: path, Bytes: stat.Size(), Modified: stat.ModTime().UnixNano(), Start: start, Duration: duration, Language: lang, ClusterDistance: clusterDistance}
	switch {
	case isNew:
		t = transcript{Version: 1, ID: rand.Text(), Source: src, ASRModel: model, Diarizer: diarModel, EmbeddingModel: embeddingModel}
	case t.Source != src || t.ASRModel != model || t.Diarizer != diarModel:
		return fmt.Errorf("%s belongs to another input or analysis settings; choose a new -out", out)
	case t.Complete:
		fmt.Fprintln(os.Stderr, "already complete:", out)
		return nil
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return err
	}
	for _, f := range files {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			if f == "nemotron-diarize" || f == nemotronWeights {
				return fmt.Errorf("%w (run cmd/cieloli-clips/setup-linux.sh --add-cuda13 and select its cuda13 runtime)", err)
			}
			if model == "2b" && f == modelFile {
				return fmt.Errorf("%w (run cmd/cieloli-clips/setup-linux.sh --add-2b)", err)
			}
			return fmt.Errorf("%w (run cmd/cieloli-clips/setup-linux.sh)", err)
		}
	}
	checkpoint := time.Now()
	d, err := newDiarizer(dir, diarModel, threads, clusterDistance)
	if err != nil {
		return err
	}
	defer d.close()
	tmp, err := os.MkdirTemp("", "cieloli-clips-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for !t.Complete {
		offset := src.Start + t.Processed
		length := blockMS
		if duration > 0 {
			length = min(length, duration-t.Processed)
		}
		samples, err := readAudio(ctx, path, offset, length)
		if err != nil {
			return err
		}
		if len(samples) == 0 && t.Processed == 0 {
			return errors.New("no audio at requested start time")
		}
		if len(samples) > 0 {
			fmt.Fprintf(os.Stderr, "analyzing %s (%0.1f s)\t%s\n", clockTime(offset), float64(len(samples))/sampleRate, filepath.Base(path))
			before := time.Now()
			parts, err := d.segments(ctx, samples)
			if err != nil {
				return err
			}
			voices, err := resolveVoices(t, store)
			if err != nil {
				return err
			}
			activity := attributeSpeakers(d.voices, samples, parts, &t, offset, voices)
			t.DiarizationMS += time.Since(before).Milliseconds()
			before = time.Now()
			words, err := transcribeAt(ctx, dir, modelFile, tmp, samples, lang, threads, offset)
			if err != nil {
				return err
			}
			t.ASRMS += time.Since(before).Milliseconds()
			alignWords(words, activity, offset, (int64(len(samples))+15)/16)
			t.Words = append(t.Words, words...)
			t.Turns = append(t.Turns, activity...)
		}
		actual := (int64(len(samples)) + 15) / 16
		t.Processed += actual
		t.Complete = actual < length || (duration > 0 && t.Processed >= duration)
		t.ProcessingMS += time.Since(checkpoint).Milliseconds()
		checkpoint = time.Now()
		if err := saveJSON(out, &t); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	fmt.Fprintf(os.Stderr, "saved %s — audio %.1fs, processing %.1fs (ASR %.1fs, diarization + embeddings %.1fs)\n",
		out, float64(t.Processed)/1000, float64(t.ProcessingMS)/1000, float64(t.ASRMS)/1000, float64(t.DiarizationMS)/1000)
	return nil
}
