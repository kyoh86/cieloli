package main

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const speakerTracksDir = "speaker-tracks"

// The numeric prefix both disambiguates display names and avoids Windows
// device names. Limit bytes as these files also live on Linux filesystems.
func speakerTrackFilename(rank int, name string) string {
	var b strings.Builder
	for _, r := range name {
		if unicode.IsControl(r) || strings.ContainsRune(`<>:"/\|?*`, r) {
			r = '_'
		}
		if b.Len()+utf8.RuneLen(r) > 200 {
			break
		}
		b.WriteRune(r)
	}
	return fmt.Sprintf("%02d-%s.srt", rank, strings.TrimSpace(b.String()))
}

func speakerTracks(lines []editCaption, limit int, rate editRate) map[string][]byte {
	if limit == 0 {
		return nil
	}
	counts := make(map[string]int)
	for _, line := range lines {
		if name := line.singleSpeaker(); name != "" {
			counts[name]++
		}
	}
	ranked := slices.SortedFunc(maps.Keys(counts), func(a, b string) int {
		if c := cmp.Compare(counts[b], counts[a]); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	files := make(map[string]string)
	for i, name := range ranked[:min(limit, len(ranked))] {
		files[name] = speakerTrackFilename(i+1, name)
	}
	groups := make(map[string][]editCaption)
	for _, line := range lines {
		file := files[line.singleSpeaker()]
		if file == "" {
			file = "その他.srt"
		}
		groups[file] = append(groups[file], line)
	}
	tracks := make(map[string][]byte, len(groups))
	for file, group := range groups {
		tracks[file] = renderSRT(group, rate, file == "その他.srt")
	}
	return tracks
}

// Old SRTs must disappear when a label or the ranking changes. Replace only
// the generated files, so other material kept in the export folder survives.
func refreshEditCaptions(dir, staging string) (err error) {
	dst := filepath.Join(dir, speakerTracksDir)
	if err := os.MkdirAll(dst, 0755); err != nil {
		return err
	}
	info, err := os.Lstat(dst)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("expected a speaker track directory at %s", dst)
	}
	existing, err := os.ReadDir(dst)
	if err != nil {
		return err
	}
	generated, err := os.ReadDir(filepath.Join(staging, speakerTracksDir))
	if err != nil {
		return err
	}
	// Backups live outside staging so even a failed rollback retains the old files.
	backup, err := os.MkdirTemp(filepath.Dir(dir), ".premiere-backup-*")
	if err != nil {
		return err
	}
	var retired, installed []string
	defer func() {
		if err != nil {
			var rollback error
			for _, file := range installed {
				rollback = errors.Join(rollback, os.Remove(filepath.Join(dst, file)))
			}
			for _, file := range retired {
				rollback = errors.Join(rollback, os.Rename(filepath.Join(backup, file), filepath.Join(dst, file)))
			}
			if rollback != nil {
				err = errors.Join(err, fmt.Errorf("restore from %s: %w", backup, rollback))
				return
			}
		}
		os.RemoveAll(backup)
	}()
	for _, e := range existing {
		if !generatedTrackName.MatchString(e.Name()) {
			continue
		}
		if !e.Type().IsRegular() {
			return fmt.Errorf("expected a regular subtitle file at %s", filepath.Join(dst, e.Name()))
		}
		if err := os.Rename(filepath.Join(dst, e.Name()), filepath.Join(backup, e.Name())); err != nil {
			return err
		}
		retired = append(retired, e.Name())
	}
	for _, e := range generated {
		file := e.Name()
		if err := os.Rename(filepath.Join(staging, speakerTracksDir, file), filepath.Join(dst, file)); err != nil {
			return err
		}
		installed = append(installed, file)
	}
	return os.Rename(filepath.Join(staging, "captions.srt"), filepath.Join(dir, "captions.srt"))
}

var generatedTrackName = regexp.MustCompile(`^(?:[0-9]{2,}-.+|その他)\.srt$`)
