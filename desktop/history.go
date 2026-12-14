package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const historyPageSize = 50

// Match the v2 final-text order, including records with only processed_text.
// A row missing all three columns remains an observable read error.
const historyFinal = "COALESCE(NULLIF(text,''),NULLIF(processed_text,''),raw_text,text)"

type historyAnchor struct {
	ID      int64   `json:"id"`
	Created *string `json:"created"`
}
type historyItem struct {
	historyAnchor

	Date    string `json:"date"`
	Preview string `json:"preview"`
}
type historyPage struct {
	Items []historyItem `json:"items"`
	More  bool          `json:"more"`
}
type historyDetail struct {
	Final        string `json:"final"`
	Raw          string `json:"raw"`
	HasAudio     bool   `json:"hasAudio"`
	MissingAudio bool   `json:"missingAudio"`
	CanPolish    bool   `json:"canPolish"`
}

func (s *store) historyPage(ctx context.Context, search string, before *historyAnchor) (historyPage, error) {
	page := historyPage{Items: []historyItem{}}
	stmt := "SELECT id,CAST(created_at AS TEXT),COALESCE(datetime(created_at,'localtime'),CAST(created_at AS TEXT),''),substr(" + historyFinal + ",1,81) FROM transcriptions WHERE 1=1"
	var args []any
	if before != nil {
		if before.Created == nil {
			stmt += " AND created_at IS NULL AND id<?"
			args = append(args, before.ID)
		} else {
			stmt += " AND ((created_at,id)<(?,?) OR created_at IS NULL)"
			args = append(args, *before.Created, before.ID)
		}
	}
	if q := strings.TrimSpace(search); q != "" {
		stmt += " AND (instr(lower(" + historyFinal + "),lower(?))>0 OR instr(lower(raw_text),lower(?))>0)"
		args = append(args, q, q)
	}
	stmt += " ORDER BY created_at DESC,id DESC LIMIT ?"
	args = append(args, historyPageSize+1)
	rows, e := s.QueryContext(ctx, stmt, args...)
	if e != nil {
		return page, e
	}
	defer rows.Close()
	for rows.Next() {
		var r historyItem
		if e = rows.Scan(&r.ID, &r.Created, &r.Date, &r.Preview); e != nil {
			return page, e
		}
		if len(page.Items) == historyPageSize {
			page.More = true
			break
		}
		runes := []rune(r.Preview)
		if len(runes) > 80 {
			r.Preview = string(runes[:80]) + "…"
		}
		r.Preview = strings.Join(strings.Fields(r.Preview), " ")
		page.Items = append(page.Items, r)
	}
	return page, rows.Err()
}
func (s *store) historyDetail(id int64) (historyDetail, error) {
	var d historyDetail
	var hasText bool
	var path string
	e := s.QueryRow("SELECT "+historyFinal+",COALESCE(raw_text,''),COALESCE(audio_path,''),COALESCE(text,'')<>'' FROM transcriptions WHERE id=?", id).Scan(&d.Final, &d.Raw, &path, &hasText)
	d.HasAudio = path != ""
	if e == nil && d.HasAudio {
		f, err := s.openRecording(path)
		if err == nil {
			f.Close()
		} else if errors.Is(err, os.ErrNotExist) {
			d.HasAudio = false
			d.MissingAudio = true
		}
	}
	baseline := d.Raw
	if baseline == "" && hasText {
		baseline = d.Final
	}
	d.CanPolish = strings.TrimSpace(baseline) != ""
	return d, e
}

// Both playback and retry open a regular recording inside this profile.
// The caller owns the open file; an outside symlink cannot redirect the open.
func (s *store) openRecording(path string) (*os.File, error) {
	dir := filepath.Dir(path)
	relDir, name := filepath.Base(dir), filepath.Base(path)
	if relDir != "audio" && relDir != "imported-audio" {
		return nil, errors.New("recording_outside_profile")
	}
	// AppKit can reopen the same folder through its resolved path, such as
	// /private/var instead of /var. Compare identities, then open via s.root.
	if filepath.Dir(dir) != s.root {
		recorded, err := os.Stat(filepath.Dir(dir))
		if err != nil {
			return nil, errors.New("recording_outside_profile")
		}
		active, err := os.Stat(s.root)
		if err != nil || !os.SameFile(recorded, active) {
			return nil, errors.New("recording_outside_profile")
		}
	}
	root, e := os.OpenRoot(s.root)
	if e != nil {
		return nil, e
	}
	defer root.Close()
	info, e := root.Lstat(filepath.Clean(relDir))
	if e != nil {
		return nil, e
	}
	if !info.IsDir() {
		return nil, errors.New("recording_outside_profile")
	}
	recordings, e := root.OpenRoot(filepath.Clean(relDir))
	if e != nil {
		return nil, e
	}
	defer recordings.Close()
	info, e = recordings.Lstat(name)
	if e != nil {
		return nil, e
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("invalid_recording")
	}
	f, e := recordings.Open(name)
	if e != nil {
		return nil, e
	}
	actual, e := f.Stat()
	if e != nil || !os.SameFile(info, actual) {
		f.Close()
		if e != nil {
			return nil, e
		}
		return nil, errors.New("recording_changed")
	}
	return f, nil
}
func (s *store) historyAudio(id int64) (*os.File, error) {
	var path string
	if e := s.QueryRow("SELECT COALESCE(audio_path,'') FROM transcriptions WHERE id=?", id).Scan(&path); e != nil {
		return nil, e
	}
	if path == "" {
		return nil, errors.New("no_recording")
	}
	return s.openRecording(path)
}
