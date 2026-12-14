package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

type libraryStep struct {
	Action, Title, Method, State, Button, Wait string
	Done, Disabled                             bool
}

// Only count files from the current analysis/edition. Selected-chapter exports
// have their own directories and do not complete the full-recording export.
func regularOutput(path string) (bool, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.Mode().IsRegular(), nil
}

func recordingSteps(r recording, exports []string) ([]libraryStep, error) {
	subtitles, err := regularOutput(filepath.Join(r.analysisDir(), "transcript.srt"))
	if err != nil {
		return nil, err
	}
	html, err := regularOutput(filepath.Join(r.output(), "chapters.html"))
	if err != nil {
		return nil, err
	}
	canExport := r.Chapters.Complete && len(r.Chapters.Chapters) > 0
	steps := []libraryStep{
		{Action: "transcribe", Title: "文字起こし・話者分離", Method: "ローカル", Done: r.Transcript.Complete},
		{Action: "match", Title: "話者照合・字幕SRT作成", Method: "ローカル", Done: r.Transcript.Complete && subtitles},
		{Action: "topics", Title: "トピック作成", Method: "OpenAI API", Done: r.Topics.Complete},
		{Action: "chapters", Title: "章・目次作成", Method: "OpenAI API", Done: r.Chapters.Complete && html},
		{Action: "proofread", Title: "字幕校正", Method: "OpenAI API", Done: r.Proof.Complete},
		{Action: "export", Title: "Premiere書き出し（全章）", Method: "ローカル", Done: canExport && slices.Contains(exports, editDirectory(nil))},
	}
	for i := range steps {
		s := &steps[i]
		s.State, s.Button = "未処理", "実行"
		if s.Done {
			s.State = "処理済み"
			if s.Action == "match" || s.Action == "export" {
				s.Button = "更新"
			} else {
				s.Disabled = true
			}
		}
		switch s.Action {
		case "transcribe":
			if !s.Done && r.Transcript.ID != "" {
				s.State, s.Button = "途中まで保存", "続きから実行"
			}
		case "match", "topics":
			if !r.Transcript.Complete {
				s.Wait = "文字起こしの完了後"
			}
			if s.Action == "topics" && !s.Done && r.Topics.Next > 0 {
				s.State, s.Button = "途中まで保存", "続きから実行"
			}
		case "chapters":
			if !r.Topics.Complete {
				s.Wait = "トピックの完了後"
			}
			if r.Chapters.Complete || (r.Topics.Complete && len(r.Topics.Topics) <= 1) {
				s.Method = "ローカル"
			}
			if r.Chapters.Complete && !html {
				s.State, s.Button = "目次HTML未作成", "HTMLを作成"
			}
		case "export":
			if !r.Chapters.Complete {
				s.Wait = "章の完了後"
			} else if !canExport {
				s.State, s.Wait = "対象外", "書き出す章なし"
			} else if s.Done && r.Proof.Next > 0 {
				proof, err := os.Stat(filepath.Join(r.output(), proofFile))
				if err != nil {
					return nil, err
				}
				srt, err := os.Stat(filepath.Join(r.output(), editDirectory(nil), "captions.srt"))
				if err != nil {
					return nil, err
				}
				if proof.ModTime().After(srt.ModTime()) {
					s.State = "校正後に要更新"
				}
			}
		case "proofread":
			s.Button = "全章を校正"
			if !r.Chapters.Complete {
				s.Wait = "章の完了後"
			} else if !canExport {
				s.State, s.Wait = "対象外", "校正する章なし"
			} else if !s.Done && r.Proof.Next > 0 {
				s.State, s.Button = "一部校正済み", "残りを校正"
			}
		}
		s.Disabled = s.Disabled || s.Wait != "" || r.Job.Running
		if r.Job.Action == "selection" {
			continue
		}
		if s.Action == jobStep(r.Job.Stage) {
			switch {
			case r.Job.Running:
				s.State = "処理中"
				if r.Job.Stage == "GPU順番待ち" {
					s.State = "GPU順番待ち"
				}
			case r.Job.Error != "" && !s.Done:
				s.State = "要再試行"
			}
		}
	}
	return steps, nil
}

func jobStep(stage string) string {
	switch stage {
	case "GPU順番待ち", "文字起こし・話者分離":
		return "transcribe"
	case "話者照合":
		return "match"
	case "トピック作成":
		return "topics"
	case "章作成":
		return "chapters"
	case "字幕校正":
		return "proofread"
	case "Premiere 書き出し":
		return "export"
	}
	return ""
}
