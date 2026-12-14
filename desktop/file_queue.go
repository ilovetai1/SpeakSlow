package main

import (
	"fmt"
	"path/filepath"
	"strings"
)

// A contiguous batch lasts until all accepted files finish. Only pending
// entries need full paths. The results are in memory and never contain text.
type queuedAudio struct {
	path, name, state string
}

type fileQueue struct {
	rows        []queuedAudio
	done, saved int
}

func (q *fileQueue) add(paths []string) {
	if len(paths) == 0 {
		return
	}
	if q.done == len(q.rows) {
		*q = fileQueue{}
	}
	for _, path := range paths {
		q.rows = append(q.rows, queuedAudio{path: path, name: strings.Clone(filepath.Base(path)), state: "等候中"})
	}
}

func (q *fileQueue) start() string {
	row := &q.rows[q.done]
	path := row.path
	row.path = ""
	row.state = "正在辨識"
	return path
}

func (q *fileQueue) finish(saved bool, state string) string {
	q.rows[q.done].state = state
	q.done++
	if saved {
		q.saved++
	}
	if q.done == len(q.rows) && q.done > 1 {
		if state == "音檔已存入歷史" {
			return fmt.Sprintf("%s %d/%d", state, q.saved, q.done)
		}
		return fmt.Sprintf("%s · 已存 %d/%d", state, q.saved, q.done)
	}
	return state
}
