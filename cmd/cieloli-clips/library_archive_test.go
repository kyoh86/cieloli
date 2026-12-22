package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSelectArchives(t *testing.T) {
	entries := []wikiEntry{
		{Episode: 11, Key: "ep:011:part:02", YouTube: "one-1234567"},
		{Episode: 11, Key: "ep:011", YouTube: "one-1234567"},
		{Episode: 12, Key: "ep:012:part:02", YouTube: "two_2222222"},
		{Episode: 12, Key: "ep:012:part:01", YouTube: "two_1111111"},
		{Episode: 13, Key: "ep:013", Twitch: "123"},
	}
	got, err := selectArchives(entries, []string{"011-12", "#11", "ep:012:part:02"})
	if err != nil || len(got) != 3 || got[0] != entries[1] || got[1] != entries[3] || got[2] != entries[2] {
		t.Fatal(got, err)
	}
	got, err = selectArchives(entries, []string{"ep:011:part:02"})
	if err != nil || len(got) != 1 || got[0] != entries[0] {
		t.Fatal(got, err)
	}
	for _, arg := range []string{"13", "12-11", "10-12", "ep:012", "ep:../x", "12-"} {
		if _, err := selectArchives(entries, []string{"11", arg}); err == nil {
			t.Errorf("accepted invalid request %s", arg)
		}
	}
}

func TestSelectArchivesIncludesInterludesWithinRanges(t *testing.T) {
	main := wikiEntry{Key: "ep:171", Episode: 171, YouTube: "wP-qzPUeYGI"}
	extra := wikiEntry{Key: "ep:171.5", Episode: 171.5, Title: "番外編", YouTube: "POtwso9XqpM"}
	next := wikiEntry{Key: "ep:172", Episode: 172, YouTube: "PC6ndiunjRs"}
	entries := []wikiEntry{extra, next, main}
	got, err := selectArchives(entries, []string{"171-172", "#171.5"})
	if err != nil || len(got) != 3 || got[0] != main || got[1] != extra || got[2] != next {
		t.Fatal(got, err)
	}
	for arg, want := range map[string]wikiEntry{"171": main, "171.5": extra, "ep:171.5": extra} {
		got, err := selectArchives(entries, []string{arg})
		if err != nil || len(got) != 1 || got[0] != want {
			t.Errorf("%s: %v, %v", arg, got, err)
		}
	}
	if name := archiveFilename(extra); name != "番外編 #171.5 [POtwso9XqpM].mp4" {
		t.Fatal(name)
	}
}

func TestArchiveLegacyNames(t *testing.T) {
	src := t.TempDir()
	l, err := openLibrary(t.TempDir(), src)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"08-0_お正月.mp4", "【配信】お正月 #8 [other_vid01].mp4", "【配信】お仕事 #190.mp4"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte("video"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	e := wikiEntry{Episode: 8, Title: "お正月", YouTube: "12345678901"}
	if r, err := l.archiveRecording(e, true); err != nil || r.Relative != "08-0_お正月.mp4" {
		t.Fatal(r, err)
	}
	e.Title = "同じ話数の別の配信"
	if r, err := l.archiveRecording(e, false); err != nil || r.ID != "" {
		t.Fatal(r, err)
	}
	e.YouTube = "other_vid01"
	if r, err := l.archiveRecording(e, true); err != nil || r.YouTube != e.YouTube {
		t.Fatal(r, err)
	}
	e.Episode, e.Title, e.YouTube = 190, "お仕事", "12345678901"
	if r, err := l.archiveRecording(e, false); err != nil || r.Relative != "【配信】お仕事 #190.mp4" {
		t.Fatal(r, err)
	}
}

func setupArchiveDownloader(t *testing.T, mock string) {
	t.Helper()
	root := t.TempDir()
	script, err := os.ReadFile("../../download-youtube.sh")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	write := func(name, s string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(s), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write("download-youtube.sh", string(script))
	write("cookies.sqlite", "dummy")
	write("mise", mock)
	write("sleep", "#!/usr/bin/env bash\nexit 0\n")
	t.Setenv("CIELOLI_FIREFOX_PROFILE", root)
	t.Setenv("PATH", root+":"+os.Getenv("PATH"))
	t.Setenv("OPENAI_API_KEY", "test")
}

func TestAudioFormatRetries(t *testing.T) {
	setupArchiveDownloader(t, `#!/usr/bin/env bash
set -eu
[[ " $* " == *" -f ba "* ]]
[[ " $* " == *" --newline "* && " $* " == *" --progress-delta 10 "* ]]
echo attempt >> "$FAILURE"
if [[ $FAILURE == login ]]; then
    echo "Sign in to confirm your age" >&2
    exit 7
fi
if [[ $(wc -l < "$FAILURE") -gt 1 ]]; then
    [[ " $* " == *" --check-formats "* ]]
    if [[ $FAILURE == transient ]]; then
        while [[ $1 != -P ]]; do shift; done
        echo audio > "$2/Ab-12345678.mka"
        exit 0
    fi
fi
echo "ERROR: [youtube] Ab-12345678: Requested format is not available. Use --list-formats for a list of available formats" >&2
exit 1
`)
	if err := os.WriteFile("ffprobe", []byte("#!/usr/bin/env bash\necho audio\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name           string
		attempts, code int
	}{
		{"transient", 2, 0},
		{"missing", 3, 1},
		{"login", 1, 7},
	} {
		t.Setenv("FAILURE", tc.name)
		path := filepath.Join(t.TempDir(), "audio.mka")
		cmd := exec.Command("./download-youtube.sh", "--place", path, "https://www.youtube.com/watch?v=Ab-12345678")
		log, err := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.code {
			t.Fatalf("%s: %v %s", tc.name, err, log)
		}
		calls, err := os.ReadFile(tc.name)
		if err != nil || strings.Count(string(calls), "attempt") != tc.attempts {
			t.Fatalf("%s: calls %q, %v, %s", tc.name, calls, err, log)
		}
		if _, err := os.Stat(path); (tc.code == 0) != (err == nil) {
			t.Fatalf("%s: unexpected placement: %v", tc.name, err)
		}
	}
}

func TestLibraryDownloadAndResume(t *testing.T) {
	for _, name := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skip(err)
		}
	}
	// The real shell script, ffprobe and library run locally. Only the network
	// download is replaced with an interrupted transfer and a one-second video.
	setupArchiveDownloader(t, `#!/usr/bin/env bash
set -eu
[[ $1 == exec && $2 == -- && $3 == env && $4 == -u && $5 == OPENAI_API_KEY && $6 == yt-dlp && -z ${OPENAI_API_KEY:-} ]]
[[ ${!#} == 'https://www.youtube.com/watch?v=Ab-12345678' ]]
while [[ $1 != -f ]]; do shift; done
format=$2
if [[ $format == ba ]]; then
    [[ " $* " == *" --remux-video mka "* ]]
fi
while [[ $1 != -P ]]; do shift; done
dir=$2
[[ $3 == -o && $4 == '%(id)s.%(ext)s' ]]
echo attempt >> calls
if [[ $format == ba ]]; then
    ffmpeg -nostdin -loglevel error -f lavfi -i anullsrc -t 1 -c:a aac "$dir/Ab-12345678.mka"
    exit 0
fi
if [[ ! -e "$dir/unfinished.mp4" ]]; then
    touch "$dir/unfinished.mp4"
    exit 1
fi
ffmpeg -nostdin -loglevel error -f lavfi -i color=size=64x64 -f lavfi -i anullsrc -t 1 -c:v mpeg4 -c:a aac "$dir/Ab-12345678.mp4"
`)
	e := wikiEntry{Episode: 9, Key: "ep:009", Title: "テスト / 動画?", YouTube: "Ab-12345678"}
	if err := saveJSON("ledger.json", map[string]any{"entries": []wikiEntry{e}}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	src := t.TempDir()
	download := func(flags ...string) error {
		args := []string{"library", "download", "-source", src, "-state", "ledger.json"}
		return libraryCommand(ctx, append(append(args, flags...), "9"))
	}
	if err := download("-audio-only", "-dry-run"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("calls"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("dry run started a download")
	}
	l, err := openLibrary(".cieloli", src)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := download("-audio-only"); err != nil {
			t.Fatal(err)
		}
	}
	audio, err := l.archiveRecording(e, true)
	if err != nil || audio.ID == "" || audio.Relative != "wiki-audio/テスト _ 動画_ #9 [Ab-12345678].mka" {
		t.Fatal(audio, err)
	}
	if samples, err := readAudio(ctx, audio.Path, 0, 500); err != nil || len(samples) != sampleRate/2 {
		t.Fatal("cannot decode audio for transcription", len(samples), err)
	}
	if err := download(); err == nil {
		t.Fatal("ignored failed video download or treated audio as a video")
	}
	if got, err := l.recordings(); err != nil || len(got) != 0 {
		t.Fatal("partial file or Wiki audio visible in video library", got, err)
	}
	for range 2 {
		if err := download(); err != nil {
			t.Fatal(err)
		}
	}
	if err := download("-audio-only"); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile("calls"); err != nil || strings.Count(string(b), "attempt") != 3 {
		t.Fatal("unexpected attempts", string(b), err)
	}
	if r, err := l.archiveRecording(e, true); err != nil || r.ID != audio.ID {
		t.Fatal("video changed Wiki input", r, err)
	}
	if r, err := l.find("9"); err != nil || r.YouTube != e.YouTube || r.Relative != "テスト _ 動画_ #9 [Ab-12345678].mp4" {
		t.Fatal(r, err)
	}
	if _, err := os.Stat("premiere"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created a second copy")
	}
}

func TestLibraryWikiFromTranscript(t *testing.T) {
	t.Run("existing video", func(t *testing.T) { testWikiTranscript(t, false) })
	t.Run("cached audio", func(t *testing.T) { testWikiTranscript(t, true) })
}

func TestWikiOpusBlockLengthAfterSeek(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip(err)
	}
	path := filepath.Join(t.TempDir(), "audio.mka")
	b, err := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "anullsrc=r=48000:cl=mono", "-t", "4.3", "-c:a", "libopus", "-cluster_time_limit", "250", path).CombinedOutput()
	if err != nil {
		if strings.Contains(string(b), "Unknown encoder") {
			t.Skip("libopus encoder unavailable")
		}
		t.Fatal(err, string(b))
	}
	for start := int64(0); start <= 4000; start += 1000 {
		pcm, err := readAudio(context.Background(), path, start, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if start < 4000 && len(pcm) != sampleRate {
			t.Fatalf("block at %dms has %d samples, expected a full second", start, len(pcm))
		}
		if start == 4000 && (len(pcm) == 0 || len(pcm) >= sampleRate) {
			t.Fatalf("last block should stop at EOF, got %d samples", len(pcm))
		}
	}
}

func testWikiTranscript(t *testing.T, audio bool) {
	src, out := t.TempDir(), t.TempDir()
	l, err := openLibrary(t.TempDir(), src)
	if err != nil {
		t.Fatal(err)
	}
	e := wikiEntry{Key: "ep:125:part:02", Episode: 125, YouTube: "abcd1234567", Title: "配信②"}
	media := filepath.Join(src, archiveFilename(e))
	if audio {
		if err := os.Mkdir(filepath.Join(src, wikiAudioDir), 0700); err != nil {
			t.Fatal(err)
		}
		media = filepath.Join(src, wikiAudioDir, "配信② #125 [abcd1234567].mka")
	}
	if err := os.WriteFile(media, []byte("media"), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := l.archiveRecording(e, true)
	if err != nil || r.ID == "" || r.Path != media {
		t.Fatal(r, err)
	}
	tr := transcript{Version: 1, ID: "stream", EmbeddingModel: embeddingModel, Complete: true,
		Source: source{Path: r.Path, Bytes: r.Bytes, Modified: r.Modified},
		Words:  []word{{span{100, 900, nil}, "こんにちは"}}}
	if err := saveJSON(filepath.Join(r.Work, "transcript.json"), tr); err != nil {
		t.Fatal(err)
	}
	if audio {
		t.Setenv("OPENAI_API_KEY", "")
		if _, err := l.find(r.Relative); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("audio must stay out of video selections", err)
		}
		args := []string{"library", "transcribe", "-source", src, "-data", l.Data, r.Relative}
		if err := libraryCommand(context.Background(), args); err != nil {
			t.Fatal("cannot resume just the local audio job", err)
		}
		job, err := readLibraryJob(r.Work)
		if err != nil || job.Action != "transcribe" || job.Stage != "完了" || job.Running {
			t.Fatal(job, err)
		}
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		fmt.Fprintf(w, `{"status":"completed","usage":{"input_tokens":3,"output_tokens":2},"output":[{"type":"message","content":[{"type":"output_text","text":%q}]}]}`, `{"events":[{"text":"挨拶をする。","check":"","refs":[1]}]}`)
	}))
	defer server.Close()
	l.endpoint = server.URL
	t.Setenv("OPENAI_API_KEY", "test")
	run := func() error { return l.processArchives(context.Background(), []wikiEntry{e}, archiveOptions{out: out}) }
	if err := run(); err != nil {
		t.Fatal(err)
	}
	md := filepath.Join(out, "125-part-02-all.md")
	if b, err := os.ReadFile(md); err != nil || !strings.Contains(string(b), "挨拶をする\n") || !strings.Contains(string(b), media) || !strings.Contains(string(b), "watch?v=abcd1234567&t=0s") {
		t.Fatal(string(b), err)
	}
	if err := os.WriteFile(md, []byte("<<採用>>"), 0600); err != nil {
		t.Fatal(err)
	}
	list := filepath.Join(out, "125-part-02-review.md")
	checklist, err := os.ReadFile(list)
	if err != nil || !strings.Contains(string(checklist), "- [ ] [00:00:00") || !strings.Contains(string(checklist), "125-part-02-all.md") {
		t.Fatal(string(checklist), err)
	}
	edited := strings.Replace(string(checklist), "- [ ]", "- [x]", 1)
	if err := os.WriteFile(list, []byte(edited), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_API_KEY", "")
	if err := os.Rename(media, media+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(md); err != nil || string(b) != "<<採用>>" || calls.Load() != 1 {
		t.Fatal("review or API calls changed", string(b), err)
	}
	if b, err := os.ReadFile(list); err != nil || string(b) != edited {
		t.Fatal("checklist changed", string(b), err)
	}
	e.YouTube = "XXXXXXXXXXX"
	if err := run(); err == nil || !strings.Contains(err.Error(), "一致しません") {
		t.Fatal("accepted mismatched archive", err)
	}
}
