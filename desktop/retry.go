package main

import (
	"context"
	"database/sql"
	"errors"
	"io"

	"path/filepath"
	"runtime"
	"strings"
)

func (s *store) lastInterrupted() (int64, error) {
	var id int64
	e := s.QueryRow("SELECT id FROM transcriptions WHERE raw_text='' AND audio_path IS NOT NULL ORDER BY id DESC LIMIT 1").Scan(&id)
	return id, e
}

type savedRecording struct {
	id                       int64
	raw, original, processed sql.NullString
	path                     string
}

func (s *store) savedRecording(id int64) (savedRecording, error) {
	rec := savedRecording{id: id}
	e := s.QueryRow("SELECT raw_text,text,processed_text,audio_path FROM transcriptions WHERE id=? AND audio_path IS NOT NULL AND audio_path<>''", id).Scan(&rec.raw, &rec.original, &rec.processed, &rec.path)
	return rec, e
}

// Update the same history row. A concurrent edit, deletion or different retry
// makes the compare-and-swap fail without overwriting the user's change.
func (s *store) retry(ctx context.Context, resources string, id int64) error {
	rec, e := s.savedRecording(id)
	if e != nil {
		return e
	}
	f, e := s.openRecording(rec.path)
	if e != nil {
		return e
	}
	defer f.Close()
	r, closeInput, e := pcmInput(ctx, resources, f)
	if e != nil {
		return e
	}
	defer closeInput()
	o, e := s.options()
	if e != nil {
		return e
	}
	var next recognition
	if runtime.GOOS == "darwin" {
		a, e := startApple(ctx, filepath.Join(resources, "apple-speech"), uid(), o.profile)
		if e != nil {
			return e
		}
		defer a.close()
		b := make([]byte, 3200)
		for {
			n, e := r.Read(b)
			if n > 0 {
				if e := a.feed(b[:n]); e != nil {
					return e
				}
			}
			if e == io.EOF {
				break
			}
			if e != nil {
				return e
			}
		}
		if e = o.startTextConverter(ctx, resources); e != nil {
			return e
		}
		defer o.converter.close()
		next.text, e = a.finish()
		a.close()
		if e != nil {
			return e
		}
		next.raw = next.text
	} else {
		real, e := filepath.EvalSymlinks(rec.path)
		if e != nil {
			return e
		}
		root, e := filepath.EvalSymlinks(s.root)
		if e != nil {
			return e
		}
		rel, e := filepath.Rel(root, real)
		if e != nil || !filepath.IsLocal(rel) {
			return errors.New("recording_outside_profile")
		}
		next, e = recognizeSherpa(ctx, resources, real)
		if e != nil {
			return e
		}
	}
	if strings.TrimSpace(next.text) == "" {
		return errors.New("no_speech")
	}
	o.fileInput = true
	final, e := s.finalizeASR(resources, next.text, o)
	if e != nil {
		return e
	}
	return s.replaceRecognition(ctx, rec, next.raw, final)
}
func (s *store) replaceRecognition(ctx context.Context, rec savedRecording, raw, final string) error {
	res, e := s.ExecContext(ctx, "UPDATE transcriptions SET raw_text=?,text=?,processed_text=NULL,updated_at=CURRENT_TIMESTAMP WHERE id=? AND audio_path=? AND text IS ? AND raw_text IS ? AND processed_text IS ?", raw, final, rec.id, rec.path, rec.original, rec.raw, rec.processed)
	if e != nil {
		return e
	}
	n, e := res.RowsAffected()
	if e != nil {
		return e
	}
	if n != 1 {
		return errors.New("history_changed")
	}
	return nil
}
