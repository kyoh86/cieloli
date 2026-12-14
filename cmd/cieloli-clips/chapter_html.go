package main

import (
	_ "embed"
	"html/template"
	"io"
	"path/filepath"
	"strings"
)

//go:embed chapters.html.tmpl
var chapterHTML string

var chapterPage = template.Must(template.New("chapters").Funcs(template.FuncMap{
	"clock":   clockTime,
	"seconds": func(ms int64) string { return strings.SplitN(clockTime(ms), ".", 2)[0] },
}).Parse(chapterHTML))

func writeChapterHTML(w io.Writer, src source, chapters []chapter, gaps []timeRange) error {
	return renderChapterHTML(w, src, chapters, gaps, "")
}

func renderChapterHTML(w io.Writer, src source, chapters []chapter, gaps []timeRange, base string) error {
	name := filepath.Base(src.Path)
	count := 0
	for _, c := range chapters {
		count += len(c.Topics)
	}
	return chapterPage.Execute(w, struct {
		Name             string
		SourcePath, Base string
		Chapters         []chapter
		Count            int
		Gaps             []timeRange
	}{strings.TrimSuffix(name, filepath.Ext(name)), src.Path, base, chapters, count, gaps})
}
