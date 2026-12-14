package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	_ "github.com/mattn/go-sqlite3"
)

const schema = `
CREATE TABLE IF NOT EXISTS transcriptions (id INTEGER PRIMARY KEY AUTOINCREMENT,text TEXT NOT NULL,raw_text TEXT,processed_text TEXT,confidence REAL,language TEXT DEFAULT 'zh-TW',duration REAL,file_size INTEGER,audio_path TEXT,created_at DATETIME DEFAULT CURRENT_TIMESTAMP,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP);
CREATE TABLE IF NOT EXISTS recording_commits(job_id TEXT PRIMARY KEY,transcription_id INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS recording_discards(job_id TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS settings(key TEXT PRIMARY KEY,value TEXT,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP);
CREATE TABLE IF NOT EXISTS dictionary(id INTEGER PRIMARY KEY AUTOINCREMENT,original TEXT NOT NULL,replacement TEXT NOT NULL,category TEXT DEFAULT '',enabled INTEGER DEFAULT 1,created_at DATETIME DEFAULT CURRENT_TIMESTAMP);
CREATE INDEX IF NOT EXISTS idx_transcriptions_created_at ON transcriptions(created_at DESC);`

type store struct {
	*sql.DB
	root      string
	retention *retentionRun
	ollama    ollamaRuntime
}

func uid() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
func dbURI(path, query string) string {
	p := filepath.ToSlash(path)
	if filepath.VolumeName(path) != "" && !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p, RawQuery: query}).String()
}

// Refuse to initialize inside an unrelated directory. In particular an
// accidentally selected v2 userData directory must never be recovery-scanned.
func checkProfile(root string) error {
	entries, e := os.ReadDir(root)
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	if len(entries) == 0 {
		return nil
	}
	for _, entry := range entries {
		if entry.Name() == "transcriptions.db" {
			return errors.New("v2 profile is read-only to the candidate; import a snapshot")
		}
	}
	for _, entry := range entries {
		if entry.Name() == "candidate.sqlite3" && entry.Type().IsRegular() {
			return nil
		}
	}
	return errors.New("select an empty directory or existing candidate profile")
}
func openStore(root string) (*store, error) {
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	// A distinct filename and directory keep a v2 database outside the write path.
	path := filepath.Join(root, "candidate.sqlite3")
	_, statErr := os.Stat(path)
	fresh := errors.Is(statErr, os.ErrNotExist)
	db, err := sql.Open("sqlite3", dbURI(path, "_busy_timeout=5000&_txlock=immediate&_foreign_keys=on"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	s := &store{DB: db, root: root}
	if fresh && runtime.GOOS == "darwin" {
		if err = s.set("ai_provider", "apple_on_device"); err != nil {
			db.Close()
			return nil, err
		}
	}
	return s, nil
}

type settingsReader interface{ QueryRow(string, ...any) *sql.Row }

func (s *store) setting(k string, v any) error { return readSetting(s, k, v) }
func readSetting(reader settingsReader, k string, v any) error {
	_, err := lookupSetting(reader, k, v)
	return err
}
func lookupSetting(reader settingsReader, k string, v any) (bool, error) {
	var raw string
	err := reader.QueryRow("SELECT value FROM settings WHERE key=?", k).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !json.Valid([]byte(raw)) {
		if text, ok := v.(*string); ok {
			*text = raw
			return true, nil
		}
	}
	return true, json.Unmarshal([]byte(raw), v)
}
func (s *store) set(k string, v any) error { return writeSetting(s, k, v) }

type sqlWriter interface {
	Exec(string, ...any) (sql.Result, error)
}

func writeSetting(w sqlWriter, k string, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	_, e = w.Exec("INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=CURRENT_TIMESTAMP", k, string(b))
	return e
}

func (s *store) applyDictionary(text string) (string, error) {
	rows, e := s.Query("SELECT original,replacement FROM dictionary WHERE enabled=1 AND original<>'' ORDER BY LENGTH(original) DESC,id")
	if e != nil {
		return "", e
	}
	defer rows.Close()
	for rows.Next() {
		var orig, repl string
		if e = rows.Scan(&orig, &repl); e != nil {
			return "", e
		}
		re, err := regexp.Compile("(?i)" + regexp.QuoteMeta(orig))
		if err != nil {
			return "", errors.New("invalid_dictionary_entry")
		}
		text = re.ReplaceAllStringFunc(text, func(string) string { return repl })
	}
	return text, rows.Err()
}
func (s *store) commit(ctx context.Context, id, raw, final, path string, size int64) (bool, error) {
	return s.record(ctx, id, raw, final, path, size, nil)
}

func (s *store) record(ctx context.Context, id, raw, final, path string, size int64, revision *historyRevision) (bool, error) {
	tx, e := s.BeginTx(ctx, nil)
	if e != nil {
		return false, e
	}
	defer tx.Rollback()
	var old int64
	e = tx.QueryRow("SELECT transcription_id FROM recording_commits WHERE job_id=?", id).Scan(&old)
	if e == nil {
		return false, nil
	}
	if !errors.Is(e, sql.ErrNoRows) {
		return false, e
	}
	var cancelled int
	if e = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM recording_discards WHERE job_id=?)", id).Scan(&cancelled); e != nil {
		return false, e
	}
	if cancelled != 0 {
		return false, errDiscard
	}
	res, e := tx.Exec("INSERT INTO transcriptions(text,raw_text,language,duration,file_size,audio_path) VALUES(?,?,'zh-TW',?,?,NULLIF(?,''))", final, raw, float64(size)/32000, size+44, path)
	if e != nil {
		return false, e
	}
	row, e := res.LastInsertId()
	if e != nil {
		return false, e
	}
	if _, e = tx.Exec("INSERT INTO recording_commits(job_id,transcription_id) VALUES(?,?)", id, row); e != nil {
		return false, e
	}
	if revision != nil {
		// Capture the revision while this transaction still owns the row.
		*revision = historyRevision{id: row, raw: sql.NullString{String: raw, Valid: true}, text: sql.NullString{String: final, Valid: true}}
		if e = tx.QueryRow("SELECT processed_text,CAST(updated_at AS TEXT) FROM transcriptions WHERE id=?", row).Scan(&revision.processed, &revision.updated); e != nil {
			return false, e
		}
	}
	return true, tx.Commit()
}

func (s *store) latest() (string, error) {
	var text string
	e := s.QueryRow("SELECT " + historyFinal + " FROM transcriptions ORDER BY created_at DESC,id DESC LIMIT 1").Scan(&text)
	if errors.Is(e, sql.ErrNoRows) {
		return "", nil
	}
	return strings.TrimSpace(text), e
}
