package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestOverlapAndSourceOffset(t *testing.T) {
	parts := intervals([]boundary{{0, 1, 1}, {160, 2, -1}, {75, 2, 1}, {110, 1, -1}})
	if len(parts) != 3 || parts[1].start != 75 || parts[1].end != 110 || !slices.Equal(parts[1].ids, []int{1, 2}) {
		t.Fatal(parts)
	}
	activity := []span{{1000, 1075, []string{"S01"}}, {1075, 1110, []string{"S01", "S02"}}, {1110, 1160, []string{"S02"}}}
	words := []word{{span{Start: 80, End: 100}, "両方"}, {span{Start: 100, End: 155}, "次"}, {span{Start: 170, End: 190}, "不明"}}
	alignWords(words, activity, 1000, 200)
	if words[0].Start != 1080 || !slices.Equal(words[0].Speakers, activity[1].Speakers) || !slices.Equal(words[1].Speakers, activity[2].Speakers) || len(words[2].Speakers) != 0 {
		t.Fatal(words)
	}
}

func TestNemotronFramesAndBackend(t *testing.T) {
	parts := speakerFrames([]byte{0, 2, 2, 130, 128, 0, 128})
	want := []interval{{10, 30, []int{1}}, {30, 40, []int{1, 7}}, {40, 50, []int{7}}, {60, 70, []int{7}}}
	if !reflect.DeepEqual(parts, want) {
		t.Fatal(parts)
	}
	dir := t.TempDir()
	// Device discovery alone is insufficient: the model can still select CPU.
	script := "#!/bin/sh\ncat >/dev/null\necho 'Device 0: NVIDIA CUDA0' >&2\necho 'nemotron3_diar: 31 layers, CPU' >&2\nprintf '\\001'\n"
	if err := os.WriteFile(filepath.Join(dir, "nemotron-diarize"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := nemotronSegments(context.Background(), dir, make([]float32, 160), 1); err == nil || !strings.Contains(err.Error(), "did not select CUDA") {
		t.Fatal(err)
	}
}

func TestReferenceNamesAndAmbiguity(t *testing.T) {
	dir := t.TempDir()
	recording := transcript{ID: "a", EmbeddingModel: embeddingModel, Speakers: []speaker{{ID: "S01", Vector: []float32{1, 0}}, {ID: "S02", Vector: []float32{0, 1}}}}
	if err := label(recording, dir, "S01", "常連", true); err != nil {
		t.Fatal(err)
	}
	if err := label(recording, dir, "S02", "ゲスト", false); err != nil {
		t.Fatal(err)
	}
	next := recording
	next.ID = "b"
	names, err := resolveNames(next, dir)
	if err != nil || names["S01"] != (identity{Name: "常連", Suggested: true}) || names["S02"].Name != "" {
		t.Fatal(names, err)
	}
	if err := label(next, dir, "S01", "別の人", false); err != nil {
		t.Fatal(err)
	}
	names, err = resolveNames(next, dir)
	if err != nil || names["S01"] != (identity{Name: "別の人"}) {
		t.Fatal(names, err)
	}
	if id, _, _ := bestMatch([]float32{1, 0}, []speaker{{ID: "甲", Vector: []float32{1, 0}}, {ID: "乙", Vector: []float32{0.99, 0.01}}}, voiceResolution{}, "", nil); id != "" {
		t.Fatal(id)
	}
}

func TestClipSelection(t *testing.T) {
	cs := []cue{{span{1000, 2200, []string{"S01"}}, "前振り"}, {span{2300, 2800, []string{"S02"}}, "オチ"}, {span{70000, 72000, []string{"S01"}}, "独り言"}}
	choices := topCandidates(cs, candidates(cs, nil, ""), 3)
	if len(choices) != 1 || choices[0].first != 0 || choices[0].last != 1 {
		t.Fatal(choices)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model    string
			Messages []struct{ Content string }
			Stream   bool
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "demo" || req.Stream || len(req.Messages) != 2 || !strings.Contains(req.Messages[1].Content, "オチ") {
			t.Errorf("request: %+v (%v)", req, err)
		}
		json.NewEncoder(w).Encode(map[string]any{"message": map[string]string{"content": `{"clips":[{"first":1,"last":2,"reason":"前振りが回収される","score":9},{"first":1,"last":10,"reason":"範囲外","score":10},{"first":1,"last":3,"reason":"長すぎる","score":10}]}`}})
	}))
	defer server.Close()
	scenes, err := selectScenes(context.Background(), server.URL, "demo", cs, nil, "オチ")
	if err != nil || len(scenes) != 1 || scenes[0].first != 0 || scenes[0].last != 1 {
		t.Fatal(scenes, err)
	}
}

func TestResumeRejectsChangedInput(t *testing.T) {
	dir := t.TempDir()
	video := filepath.Join(dir, "input.mkv")
	out := filepath.Join(dir, "analysis.json")
	if err := os.WriteFile(video, []byte("sample"), 0600); err != nil {
		t.Fatal(err)
	}
	stat, err := os.Stat(video)
	if err != nil {
		t.Fatal(err)
	}
	original := transcript{Version: 1, ID: "sample", Source: source{Path: video, Bytes: stat.Size(), Modified: stat.ModTime().UnixNano(), Language: "ja"}, EmbeddingModel: embeddingModel, Complete: true}
	if err := saveJSON(out, original); err != nil {
		t.Fatal(err)
	}
	if err := analyze(context.Background(), video, out, "", dir, "ja", "nano", "auto", 0, 0, 1, 0.5); err != nil {
		t.Fatal(err)
	}
	if err := analyze(context.Background(), video, out, "", dir, "ja", "nano", "auto", 1000, 0, 1, 0.5); err == nil {
		t.Fatal("accepted a different start time")
	}
	if err := analyze(context.Background(), video, out, "", dir, "ja", "nano", "auto", 0, 0, 1, 0.94); err == nil {
		t.Fatal("accepted a different clustering distance")
	}
	if err := analyze(context.Background(), video, out, "", dir, "ja", "2b", "auto", 0, 0, 1, 0.5); err == nil {
		t.Fatal("resumed Nano output with the 2B model")
	}
	if err := analyze(context.Background(), video, out, "", dir, "ja", "auto", nemotronModel, 0, 0, 1, 0); err == nil {
		t.Fatal("resumed sherpa output with Nemotron")
	}
	original.Diarizer, original.ASRModel = nemotronModel, "2b"
	if err := saveJSON(out, original); err != nil {
		t.Fatal(err)
	}
	if err := analyze(context.Background(), video, out, "", dir, "ja", "auto", "auto", 0, 0, 1, 0); err != nil {
		t.Fatal(err)
	}
}

func TestSilentBlockAfterSpeech(t *testing.T) {
	tmp := t.TempDir()
	binDir := filepath.Join(tmp, "crispasr")
	if err := os.Mkdir(binDir, 0700); err != nil {
		t.Fatal(err)
	}
	// CrispASR v0.8.57 exits successfully without writing a file for a silent block.
	if err := os.WriteFile(filepath.Join(binDir, "crispasr"), []byte("#!/bin/sh\necho \"crispasr: warning: no speech detected in 'input.wav'\" >&2\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "asr.json"), []byte("previous block"), 0600); err != nil {
		t.Fatal(err)
	}
	words, err := transcribe(context.Background(), tmp, "nano.gguf", tmp, make([]float32, 16000), "ja", 1)
	if err != nil || len(words) != 0 {
		t.Fatal(words, err)
	}
}

func TestRestoreASRText(t *testing.T) {
	for _, tc := range []struct {
		text        string
		timed, want []string
	}{
		{"嬉しいかな。悲しいけど。", []string{"しい", "かな", "しい", "けど"}, []string{"嬉しい", "かな", "悲しい", "けど"}},
		{"心臓のところが。", []string{"心", "の", "ところ", "が"}, []string{"心臓", "の", "ところ", "が"}},
		{"心臓。悲しい。", []string{"心", "しい"}, []string{"心臓", "悲しい"}},
		{"ここは心臓。", []string{"ここ", "は", "心"}, []string{"ここ", "は", "心臓"}},
		{"心の声です。", []string{"心", "の", "声", "です"}, []string{"心", "の", "声", "です"}},
		{"Hello, world!", []string{"Hello", "world"}, []string{"Hello", "world"}},
	} {
		t.Run(tc.text, func(t *testing.T) {
			var words []word
			for i, token := range tc.timed {
				start := int64(i * 200)
				words = append(words, word{span: span{Start: start, End: start + 150}, Text: token})
			}
			if err := restoreASRText(tc.text, words); err != nil {
				t.Fatal(err)
			}
			for i, w := range words {
				start := int64(i * 200)
				if w.Text != tc.want[i] || w.Start != start || w.End != start+150 {
					t.Fatalf("word %d: %+v, want %q at %d..%d", i, w, tc.want[i], start, start+150)
				}
			}
		})
	}
	if err := restoreASRText("悲しい", []word{{Text: "違う"}}); !errors.Is(err, errWordTiming) {
		t.Fatalf("unmatched timed word should trigger an alignment retry: %v", err)
	}
}

func TestRetryUnalignedAudioKeepsSourceTimes(t *testing.T) {
	tmp := t.TempDir()
	binDir := filepath.Join(tmp, "crispasr")
	if err := os.Mkdir(binDir, 0700); err != nil {
		t.Fatal(err)
	}
	const fakeASR = `#!/bin/sh
while test "$#" -gt 0; do
  case "$1" in
    -f) shift; wav="$1" ;;
    -of) shift; base="$1" ;;
  esac
  shift
done
if test "$(wc -c < "$wav")" -gt 160100; then
  echo 'crispasr: error: word timestamps required' >&2
  exit 31
fi
echo '{"transcription":[{"text":"声","words":[{"text":"声","offsets":{"from":100,"to":200}}]}]}' > "$base.json"
`
	if err := os.WriteFile(filepath.Join(binDir, "crispasr"), []byte(fakeASR), 0700); err != nil {
		t.Fatal(err)
	}
	// Split in the only quiet frame, at 3s, then map the second result back.
	samples := make([]float32, 6*sampleRate)
	for i := range samples {
		samples[i] = 0.4
	}
	clear(samples[3*sampleRate : 3*sampleRate+sampleRate/50])
	got, err := transcribe(context.Background(), tmp, "nano.gguf", tmp, samples, "ja", 1)
	if err != nil || len(got) != 2 || got[0].Start != 100 || got[0].End != 200 || got[1].Start != 3100 || got[1].End != 3200 {
		t.Fatalf("words: %+v, err %v", got, err)
	}
}

func TestShortAlignmentRetry(t *testing.T) {
	// Episode 2 needed clean decoding. Episode 1 part 2 had no timed
	// words in either mode until VAD included more context. In episode 27
	// greedy decoding looped on ごめんなさい even with that extra padding.
	// In episode 70 even beam search looped on トン until the final split.
	const fakeASR = `#!/bin/sh
set -eu
case " $* " in *" --strict-pipeline "*" --require-word-timestamps "*) ;; *) exit 2 ;; esac
pad=
beam=
while test "$#" -gt 0; do
  case "$1" in
    --transcript-mode) shift; mode="$1" ;;
    --vad-speech-pad-ms) shift; pad="$1" ;;
    --beam-size) shift; beam="$1" ;;
    -f) shift; wav="$1" ;;
    -of) shift; base="$1" ;;
  esac
  shift
done
echo "$mode${pad:+ pad=$pad}${beam:+ beam=$beam}" >> "$base.calls"
case "$SCENARIO:$mode:$beam" in
  other:*|clean_error:clean:*|beam_error:*:3)
    echo "model load failed" >&2
    exit 1 ;;
esac
if test "$beam" = 3 && test "$SCENARIO" = beam; then
  echo '{"transcription":[{"text":"ごめんなさい。","words":[{"text":"ごめん","offsets":{"from":280,"to":470}},{"text":"なさい","offsets":{"from":470,"to":620}}]}]}' > "$base.json"
  exit 0
fi
if test "$pad" = 500 && test "$SCENARIO" = padded; then
  echo '{"transcription":[{"text":"うそうそうそうそ。","words":[{"text":"うそうそうそうそ","offsets":{"from":1710,"to":3150}}]}]}' > "$base.json"
  exit 0
fi
if test "$pad" = 500 && test "$SCENARIO" = adjacent; then
  echo '{"transcription":[{"text":"前後","words":[{"text":"前","offsets":{"from":1670,"to":3120}},{"text":"後","offsets":{"from":4180,"to":6190}}]}]}' > "$base.json"
  exit 0
fi
case "$SCENARIO" in
  split|split_error|empty)
    bytes=$(wc -c < "$wav")
    if test "$bytes" -lt 96000; then
      if test "$SCENARIO" = empty; then
        echo '{"transcription":[]}' > "$base.json"
      elif test "$bytes" -lt 64000; then
        echo '{"transcription":[{"text":"うんうん","words":[{"text":"うんうん","offsets":{"from":1120,"to":1740}}]}]}' > "$base.json"
      elif test "$SCENARIO" = split_error; then
        echo "model load failed" >&2
        exit 1
      else
        echo '{"transcription":[{"text":"トントン","words":[{"text":"トントン","offsets":{"from":100,"to":740}}]}]}' > "$base.json"
      fi
      exit 0
    fi ;;
esac
case "$SCENARIO:$mode:$pad:$beam" in
  *:verbatim::|unaligned:*|padded:*|beam:*|beam_error:*|split*:*|tiny:*)
    echo "whisper_backend_init_gpu: no GPU found" >&2
    echo "crispasr[cohere_v2]: word timestamps: CTC alignment failed (35 frames for 156 labels)" >&2
    echo "word timestamps required" >&2
    exit 31 ;;
esac
if test "$SCENARIO" = empty; then
  echo '{"transcription":[]}' > "$base.json"
else
  echo '{"transcription":[{"text":"そういうことね。","words":[{"text":"そういうことね","offsets":{"from":2690,"to":3570}}]}]}' > "$base.json"
fi
`
	for _, scenario := range []string{"recovered", "padded", "adjacent", "beam", "beam_error", "split", "split_error", "tiny", "unaligned", "empty", "other", "clean_error"} {
		t.Run(scenario, func(t *testing.T) {
			tmp := t.TempDir()
			bin := filepath.Join(tmp, "crispasr", "crispasr")
			if err := os.Mkdir(filepath.Dir(bin), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(bin, []byte(fakeASR), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SCENARIO", scenario)
			n, origin := 63040, int64(16725800)
			if scenario == "adjacent" {
				n, origin = 6980*16, 4160840
			} else if scenario == "beam" {
				n, origin = 43840, 511880
			} else if scenario == "tiny" {
				n = 2*sampleRate - 1
			}
			samples := make([]float32, n)
			if strings.HasPrefix(scenario, "split") {
				origin = 8276520
				for i := range samples {
					samples[i] = 0.4
				}
				clear(samples[1720*16 : 1740*16])
			}
			got, err := transcribeAt(context.Background(), tmp, "test.gguf", tmp, samples, "ja", 1, origin)
			const lastRetries = "verbatim pad=500\nverbatim beam=3\n"
			const splitCalls = lastRetries + "verbatim\nverbatim\n"
			wantCalls := "verbatim\nclean\n"
			switch scenario {
			case "recovered":
				if err != nil || len(got) != 1 || got[0].Start != 2690 || got[0].End != 3570 || got[0].Text != "そういうことね" {
					t.Fatal(got, err)
				}
			case "padded":
				wantCalls += "verbatim pad=500\n"
				if err != nil || len(got) != 1 || got[0].Start != 1710 || got[0].End != 3150 || got[0].Text != "うそうそうそうそ" {
					t.Fatal(got, err)
				}
			case "adjacent":
				wantCalls = "verbatim\nverbatim pad=500\n"
				if err != nil || len(got) != 2 || got[0].Start != 1670 || got[1].End != 6190 {
					t.Fatal(got, err)
				}
			case "beam":
				wantCalls += lastRetries
				if err != nil || len(got) != 2 || got[0].Start != 280 || got[1].End != 620 || got[0].Text+got[1].Text != "ごめんなさい" {
					t.Fatal(got, err)
				}
			case "split":
				wantCalls += splitCalls
				if err != nil || len(got) != 2 || got[0].Start != 1120 || got[0].End != 1720 || got[1].Start != 1820 || got[1].End != 2460 || got[0].Text+got[1].Text != "うんうんトントン" {
					t.Fatal(got, err)
				}
			case "tiny":
				wantCalls += lastRetries
				if !errors.Is(err, errWordTiming) || !strings.Contains(err.Error(), "04:38:45.800–04:38:47.800") {
					t.Fatal(err)
				}
			case "other", "clean_error", "beam_error", "split_error":
				if scenario == "other" {
					wantCalls = "verbatim\n"
				} else if scenario == "beam_error" {
					wantCalls += lastRetries
				} else if scenario == "split_error" {
					wantCalls += splitCalls
				}
				if len(got) != 0 || err == nil || !strings.Contains(err.Error(), "model load failed") {
					t.Fatal(err)
				}
			default:
				wantCalls += lastRetries + "verbatim\n"
				if scenario == "empty" {
					wantCalls += "verbatim\n"
				}
				if !errors.Is(err, errWordTiming) || !strings.Contains(err.Error(), "04:38:45.800–04:38:49.740") ||
					!strings.Contains(err.Error(), "35 frames for 156 labels") || strings.Contains(err.Error(), "no GPU found") {
					t.Fatal(err)
				}
			}
			if calls, err := os.ReadFile(filepath.Join(tmp, "asr.calls")); err != nil || string(calls) != wantCalls {
				t.Fatal(string(calls), err)
			}
		})
	}
}
