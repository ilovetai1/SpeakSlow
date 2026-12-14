package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var errUnverifiableLegacyPCM = errors.New("missing committed WAV for legacy PCM comparison")

var legacyJobName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

// Accept an explicitly supplied staging directory of v2 recovery-file copies.
// OpenRoot confines even legacy paths to that directory. Only committed audio
// is referenced by the published DB; any failure discards the staged import.
func (s *store) importRecovery(ctx context.Context, copies, dest string) error {
	if copies == "" {
		return nil
	}
	root, e := os.OpenRoot(copies)
	if e != nil {
		return e
	}
	defer root.Close()
	migrate := func(id, name string, skip int64) error {
		source, e := openImportRegular(root, name)
		if errors.Is(e, os.ErrNotExist) {
			if name == ".recovery.pcm" {
				return nil
			}
			return errors.New("missing recording for recovery marker")
		}
		if e != nil {
			return e
		}
		defer source.Close()
		stat, e := source.Stat()
		if e != nil {
			return e
		}
		if !stat.Mode().IsRegular() {
			return errors.New("invalid recovery file")
		}
		size := (stat.Size() - skip) / 2 * 2
		if size < 48000 {
			return nil
		}
		if size > maxPCM {
			return errors.New("audio_too_long")
		}
		if name == ".recovery.pcm" {
			if e = s.checkLegacyPCM(ctx, source, size); e != nil {
				return e
			}
		}
		if _, e = source.Seek(skip, io.SeekStart); e != nil {
			return e
		}
		dir := filepath.Join(s.root, "imported-audio")
		if e = os.MkdirAll(dir, 0700); e != nil {
			return e
		}
		name = uid() + ".wav"
		file, e := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		defer file.Close()
		if _, e = file.Write(header(size)); e != nil {
			return e
		}
		if _, e = io.CopyN(file, importReader{ctx, source}, size); e != nil {
			return e
		}
		if e = file.Sync(); e != nil {
			return e
		}
		if e = file.Close(); e != nil {
			return e
		}
		_, e = s.commit(ctx, id, "", "（上次中斷的錄音・尚未轉錄）", filepath.Join(dest, "imported-audio", name), size)
		return e
	}
	// The original inode and timestamps used by v2 to name a legacy receipt
	// do not identify an independently copied PCM file.
	if e = migrate(uid(), ".recovery.pcm", 0); e != nil {
		return e
	}
	info, e := root.Lstat("recordings")
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	if !info.IsDir() {
		return errors.New("invalid recovery directory")
	}
	pending, e := root.Open("recordings")
	if e != nil {
		return e
	}
	defer pending.Close()
	opened, e := pending.Stat()
	if e != nil {
		return e
	}
	if !os.SameFile(opened, info) {
		return errors.New("copy changed during import")
	}
	for {
		entries, readErr := pending.ReadDir(128)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return readErr
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			id, ok := strings.CutSuffix(entry.Name(), ".json")
			if !ok || !legacyJobName.MatchString(id) {
				continue
			}
			meta, e := openImportRegular(root, filepath.Join("recordings", entry.Name()))
			if e != nil {
				return e
			}
			var marker struct {
				ID      string
				Discard bool
			}
			b, e := io.ReadAll(io.LimitReader(meta, 4097))
			meta.Close()
			if e != nil || len(b) > 4096 || json.Unmarshal(b, &marker) != nil || marker.ID != id {
				return errors.New("invalid recovery marker")
			}
			if marker.Discard {
				continue
			}
			var seen int
			if e = s.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM recording_commits WHERE job_id=? UNION ALL SELECT 1 FROM recording_discards WHERE job_id=?)", id, id).Scan(&seen); e != nil {
				return e
			}
			if seen != 0 {
				continue
			}
			name := filepath.Join("recordings", id+".wav.part")
			if _, e = root.Stat(name); errors.Is(e, os.ErrNotExist) {
				name = filepath.Join("audio", "rec_"+id+".wav")
			} else if e != nil {
				return e
			}
			if e = migrate(id, name, 44); e != nil {
				return e
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
	}
}

// A crash can leave both the legacy PCM and its saved WAV/receipt. Identical
// samples alone do not prove whether these were distinct recording sessions.
func (s *store) checkLegacyPCM(ctx context.Context, source *os.File, size int64) error {
	rows, err := s.QueryContext(ctx, `SELECT c.job_id,coalesce(t.audio_path,''),coalesce(t.file_size,0) FROM recording_commits c JOIN transcriptions t ON t.id=c.transcription_id
		WHERE c.job_id LIKE 'legacy-%' AND length(c.job_id)=71`)
	if err != nil {
		return err
	}
	defer rows.Close()
	digest := func(f *os.File, offset int64) ([]byte, error) {
		h := sha256.New()
		_, e := io.CopyN(h, importReader{ctx, io.NewSectionReader(f, offset, size)}, size)
		return h.Sum(nil), e
	}
	var original []byte
	for rows.Next() {
		var id, path string
		var wavBytes int64
		if err = rows.Scan(&id, &path, &wavBytes); err != nil {
			return err
		}
		if path == "" {
			// v2 records the canonical WAV byte count (PCM plus a 44-byte header).
			// A missing or matching length cannot distinguish two recordings.
			if wavBytes <= 44 || wavBytes == size+44 {
				return errUnverifiableLegacyPCM
			}
			continue
		}
		name := filepath.Base(path)
		if name != "rec_"+id+".wav" {
			continue
		}
		f, e := os.Open(filepath.Join(s.root, "imported-audio", name))
		if e != nil {
			return e
		}
		info, e := f.Stat()
		if e != nil {
			f.Close()
			return e
		}
		if info.Size() != size+44 {
			f.Close()
			continue
		}
		sum, e := digest(f, 44)
		f.Close()
		if e != nil {
			return e
		}
		if original == nil {
			original, e = digest(source, 0)
			if e != nil {
				return e
			}
		}
		if bytes.Equal(original, sum) {
			return errors.New("legacy PCM matches committed audio; verify the separate recovery copies")
		}
	}
	return rows.Err()
}
