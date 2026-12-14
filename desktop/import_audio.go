package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// The operator provides a directory containing copies of the referenced media.
// Never resolve paths recorded by another installation against the live system.
func (s *store) importAudio(ctx context.Context, copies, dest string, opts importOptions, report *importReport) error {
	tx, err := s.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// SQLite owns the distinct-path index. Keep only one referenced filename
	// and one copy buffer in Go, even for profiles with many recordings.
	if _, err = tx.ExecContext(ctx, `CREATE TEMP TABLE import_audio_paths(original TEXT PRIMARY KEY, basename TEXT NOT NULL UNIQUE, target TEXT)`); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT audio_path FROM transcriptions WHERE audio_path IS NOT NULL AND audio_path<>''`)
	if err != nil {
		return err
	}
	defer rows.Close()
	if !rows.Next() {
		return rows.Err()
	}
	if copies == "" && opts.allowMissing {
		if err = rows.Close(); err != nil {
			return err
		}
		res, e := tx.ExecContext(ctx, "UPDATE transcriptions SET audio_path=NULL WHERE audio_path IS NOT NULL AND audio_path<>''")
		if e != nil {
			return e
		}
		if report.MissingRows, e = res.RowsAffected(); e != nil {
			return e
		}
		return tx.Commit()
	}
	if copies == "" {
		return errors.New("snapshot references recordings; supply -import-audio with their separate copies")
	}
	root, err := os.OpenRoot(copies)
	if err != nil {
		return err
	}
	defer root.Close()
	dir := filepath.Join(s.root, "imported-audio")
	if err = os.Mkdir(dir, 0700); err != nil {
		return err
	}
	var copied int64
	for {
		var old string
		if err = rows.Scan(&old); err != nil {
			return err
		}
		name := filepath.Base(strings.ReplaceAll(old, "\\", "/"))
		if !filepath.IsLocal(name) || name == "." {
			return errors.New("invalid snapshot audio path")
		}
		var target any = filepath.Join(dest, "imported-audio", name)
		if opts.allowMissing {
			if _, e := root.Lstat(name); errors.Is(e, os.ErrNotExist) {
				target = nil
			} else if e != nil {
				return e
			}
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO temp.import_audio_paths VALUES(?,?,?) ON CONFLICT(basename) DO NOTHING`, old, strings.ToLower(name), target)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.New("ambiguous snapshot audio basenames")
		}
		if target != nil {
			if err = copyMedia(ctx, root, name, filepath.Join(dir, name)); err != nil {
				if errors.Is(err, os.ErrExist) {
					return errors.New("ambiguous snapshot audio basenames")
				}
				return err
			}
			copied++
			if opts.progress != nil {
				opts.progress(copied)
			}
		}
		if !rows.Next() {
			break
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if err = rows.Close(); err != nil {
		return err
	}
	if opts.allowMissing {
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM transcriptions t JOIN temp.import_audio_paths m ON m.original=t.audio_path WHERE m.target IS NULL`).Scan(&report.MissingRows); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE transcriptions SET audio_path=(SELECT target FROM temp.import_audio_paths WHERE original=transcriptions.audio_path) WHERE audio_path IS NOT NULL AND audio_path<>''`); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DROP TABLE temp.import_audio_paths"); err != nil {
		return err
	}
	return tx.Commit()
}
func copyMedia(ctx context.Context, root *os.Root, name, to string) error {
	in, e := openImportRegular(root, name)
	if e != nil {
		return e
	}
	defer in.Close()
	before, e := in.Stat()
	if e != nil {
		return e
	}
	out, e := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	copied, e := io.Copy(out, importReader{ctx, in})
	if e == nil {
		after, statErr := in.Stat()
		if statErr != nil {
			e = statErr
		} else if copied != before.Size() || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
			e = errors.New("copy changed during import")
		}
	}
	if e == nil {
		e = out.Sync()
	}
	closeErr := out.Close()
	if e != nil {
		return e
	}
	return closeErr
}

type importReader struct {
	ctx    context.Context
	source io.Reader
}

func (r importReader) Read(buf []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.source.Read(buf)
}

// Refuse a link or a special file before opening staged media. Compare the
// open descriptor to the directory entry before consuming any bytes.
func openImportRegular(root *os.Root, name string) (*os.File, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("expected regular copy")
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		f.Close()
		if err != nil {
			return nil, err
		}
		return nil, errors.New("copy changed during import")
	}
	return f, nil
}
