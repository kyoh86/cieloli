package main

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPremiereChapterEdit(t *testing.T) {
	m := editMedia{Name: "日&本 #1.mp4", URL: editFileURL("/mnt/d/mv/日&本 #1.mp4"), Rate: editRate{Base: 25}, Frames: 500, Width: 1920, Height: 1080, Channels: 2, SampleHz: 44100, Field: "none"}
	rec := transcript{Source: source{Start: 4000, Duration: 12000, Language: "ja"}, Processed: 12000}
	chapters := []chapter{
		{ID: "C01", Title: "<前>", timeRange: timeRange{4800, 7800}},
		{ID: "C02", Title: "後", timeRange: timeRange{8020, 15000}},
	}
	full, err := chapterCuts(rec, chapters, m, nil)
	if err != nil {
		t.Fatal(err)
	}
	if full[0].In != 100 || full[0].Out != 201 || full[1].In != 201 || full[1].Out != 400 || full[1].End != 300 {
		t.Fatalf("analysis range and gap must be preserved: %+v", full)
	}
	for _, ids := range [][]string{{"C01", "C01"}, {"C03"}} {
		if _, err := chapterCuts(rec, chapters, m, ids); err == nil {
			t.Fatalf("accepted %v", ids)
		}
	}
	cuts, err := chapterCuts(rec, chapters, m, []string{"C02", "C01"})
	if err != nil {
		t.Fatal(err)
	}
	// A word straddles the cut; its text belongs only to the earlier chapter.
	rec.Words = []word{
		{span{8020, 8090, []string{"S02"}}, "二"},
		{span{7980, 8070, []string{"S01"}}, "一"},
	}
	lines := editCaptions(rec, cuts, m.Rate, map[string]identity{"S01": {Name: "花子"}, "S02": {Name: "推測", Suggested: true}})
	srt, count := renderSRT(lines, m.Rate, true), len(lines)
	want := "1\n00:00:00,000 --> 00:00:00,280\n二\n\n2\n00:00:11,840 --> 00:00:12,000\n花子　一\n\n"
	if count != 2 || string(srt) != want {
		t.Fatalf("rebased captions: %q", srt)
	}
	b, err := editSequenceXML(m, cuts)
	if err != nil {
		t.Fatal(err)
	}
	type clip struct {
		ID    string   `xml:"id,attr"`
		Name  string   `xml:"name"`
		Start int64    `xml:"start"`
		End   int64    `xml:"end"`
		In    int64    `xml:"in"`
		Out   int64    `xml:"out"`
		Links []string `xml:"link>linkclipref"`
	}
	var doc struct {
		Duration int64  `xml:"sequence>duration"`
		Video    []clip `xml:"sequence>media>video>track>clipitem"`
		Audio    []struct {
			Clips []clip `xml:"clipitem"`
		} `xml:"sequence>media>audio>track"`
		Markers []string `xml:"sequence>marker>name"`
	}
	if err := xml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Duration != 300 || len(doc.Video) != 2 || len(doc.Audio) != 2 || len(doc.Markers) != 2 || doc.Markers[1] != "C01 <前>" {
		t.Fatalf("unexpected timeline: %+v", doc)
	}
	for _, track := range [][]clip{doc.Video, doc.Audio[0].Clips, doc.Audio[1].Clips} {
		if len(track) != 2 || track[0].In != 201 || track[0].Out != 400 || track[0].Start != 0 || track[0].End != track[1].Start || track[1].End != 300 || track[1].Name != "C01 <前>" {
			t.Fatalf("A/V cuts: %+v", track)
		}
		for i, c := range track {
			if strings.Join(c.Links, ",") != strings.Join([]string{doc.Video[i].ID, doc.Audio[0].Clips[i].ID, doc.Audio[1].Clips[i].ID}, ",") {
				t.Fatalf("unlinked: %+v", c)
			}
		}
	}
	if strings.Count(string(b), "<pathurl>") != 1 || !strings.Contains(string(b), "file://localhost/D%3a/mv/%E6%97%A5&amp;%E6%9C%AC%20%231.mp4") {
		t.Fatalf("missing escaped shared source URL: %s", m.URL)
	}
}

func TestPremiereFractionalRate(t *testing.T) {
	r, err := parseEditRate("30000/1001")
	if err != nil || !r.NTSC || r.Base != 30 || r.frame(3603600) != 108000 || r.millis(108000) != 3603600 {
		t.Fatal(r, err)
	}
	if _, err := parseEditRate("0/0"); err == nil {
		t.Fatal("accepted missing frame rate")
	}
}

func TestPremiereRefreshCaptions(t *testing.T) {
	dir := t.TempDir()
	for _, labels := range []string{"最初", "訂正"} {
		if err := saveEdit(dir, []byte("same cut"), []byte(labels), nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := saveEdit(dir, []byte("another cut"), []byte("別の字幕"), nil); err == nil {
		t.Fatal("overwrote a different edit")
	}
	srt, err := os.ReadFile(filepath.Join(dir, "captions.srt"))
	if err != nil || string(srt) != "訂正" {
		t.Fatalf("captions after rejected update: %q, %v", srt, err)
	}
}
