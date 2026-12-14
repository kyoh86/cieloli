package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
)

type topicSelection struct {
	Format         string  `json:"format"`
	TranscriptID   string  `json:"transcript_id"`
	TranscriptPath string  `json:"transcript_path"`
	Source         source  `json:"source"`
	Topics         []topic `json:"topics"`
}

func pickCommand(f *flag.FlagSet, args []string) error {
	out := f.String("out", "", "save the given topic IDs as a selection JSON (in argument order)")
	group := f.String("chapter", "", "show the topics in one chapter, e.g. C03")
	format := f.String("format", "text", "chapter catalog display format: text or html")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() < 1 || (*out == "" && f.NArg() != 1) || (*out != "" && (*group != "" || *format != "text")) {
		return errors.New("usage: pick TOPICS.json  |  pick -out SELECTION.json TOPICS.json T001 [T002 ...]")
	}
	data, err := os.ReadFile(f.Arg(0))
	if err != nil {
		return err
	}
	var doc struct {
		catalog
		Chapters []chapter `json:"chapters"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return err
	}
	c := doc.catalog
	if (c.Format != catalogFormat && c.Format != chapterFormat) || c.TranscriptID == "" || !c.Complete {
		return errors.New("pick requires a completed topic catalog")
	}
	if *out == "" {
		if c.Format == chapterFormat {
			if *format == "html" && *group == "" {
				return writeChapterHTML(os.Stdout, c.Source, doc.Chapters, c.Gaps)
			}
			if *format != "text" {
				return errors.New("use -format html for the full chapter catalog or -chapter ID for text")
			}
			if *group == "" {
				printChapterIndex(doc.Chapters)
				return nil
			}
			for _, section := range doc.Chapters {
				if section.ID == *group {
					printCatalog(catalog{Topics: section.Topics})
					return nil
				}
			}
			return fmt.Errorf("unknown chapter %q", *group)
		}
		if *format != "text" || *group != "" {
			return errors.New("generate a chapter catalog with chapters -out CHAPTERS.json TOPICS.json first")
		}
		printCatalog(c)
		return nil
	}
	available := make(map[string]topic, len(c.Topics))
	for _, section := range doc.Chapters {
		for _, t := range section.Topics {
			available[t.ID] = t
		}
	}
	for _, item := range c.Topics {
		available[item.ID] = item
	}
	selection := topicSelection{
		Format: "cieloli.selection.v1", TranscriptID: c.TranscriptID, TranscriptPath: c.TranscriptPath,
		Source: c.Source, Topics: []topic{},
	}
	for _, id := range f.Args()[1:] {
		item, ok := available[id]
		if !ok {
			return fmt.Errorf("unknown or repeated topic ID %q", id)
		}
		selection.Topics = append(selection.Topics, item)
		delete(available, id)
	}
	lock, err := lockOutput(*out)
	if err != nil {
		return err
	}
	defer lock.Close()
	var old topicSelection
	if data, err := os.ReadFile(*out); err == nil {
		if json.Unmarshal(data, &old) != nil || old.Format != selection.Format || old.TranscriptID != c.TranscriptID || old.Source != c.Source {
			return fmt.Errorf("%s already exists and is not a selection for this transcript", *out)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := saveJSON(*out, &selection); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "saved %d topics: %s\n", len(selection.Topics), *out)
	return nil
}
