package main

import (
	"context"
	"database/sql"
	"errors"
	sqlite3 "github.com/mattn/go-sqlite3"
	"os"
	"path/filepath"
	"syscall"
)

type importStage struct {
	path      string
	cleanup   func(bool) error
	reclaimed bool
}

var errImportBusy = errors.New("another import is active")
var errUnknownStage = errors.New("unrecognized import workspace")
var errImportCleanup = errors.New("import staging cleanup failed")

func importIssue(err error) string {
	var dbErr sqlite3.Error
	switch {
	case errors.Is(err, errUnverifiableLegacyPCM):
		return "缺少已救援錄音的 WAV，無法確認舊 PCM 是否重複。請提供 WAV 複本，或改用不含 .recovery.pcm 的救援資料夾。"
	case errors.Is(err, errImportBusy):
		return "已有另一個匯入正在使用此目的地"
	case errors.Is(err, errUnknownStage):
		return "無法確認暫存資料夾的來源，請改用新的目的地"
	case errors.Is(err, errImportCleanup):
		return "未能清理匯入暫存資料夾，目的資料尚未啟用"
	case errors.Is(err, context.Canceled):
		return "匯入已取消"
	case errors.Is(err, os.ErrExist):
		return "目的地已存在，請指定新的資料夾名稱"
	case errors.Is(err, os.ErrNotExist):
		return "找不到快照、音檔複本或目的地的上層資料夾"
	case errors.Is(err, syscall.ENOSPC), errors.As(err, &dbErr) && dbErr.Code == sqlite3.ErrFull:
		return "磁碟空間不足，匯入未完成"
	case errors.Is(err, os.ErrPermission):
		return "無法讀取來源或寫入目的地"
	}
	switch err.Error() {
	case "expected standalone .snapshot export", "invalid snapshot", "snapshot has sidecars":
		return "請選擇獨立的 .snapshot 複本；如有 WAL 或 journal，須先匯出完整快照"
	case "invalid snapshot integrity", "unexpected snapshot schema", "import validation failed":
		return "快照未通過 SQLite 或資料表檢查"
	case "destination must be new", "destination inside existing profile":
		return "請指定新資料夾，並放在現有 SpeakSlow 資料夾之外"
	case "snapshot references recordings; supply -import-audio with their separate copies":
		return "快照含錄音參照，請提供分離的音檔複本"
	case "ambiguous snapshot audio basenames":
		return "不同來源的錄音名稱相同，無法對應複本"
	case "legacy PCM matches committed audio; verify the separate recovery copies":
		return "舊 PCM 與已提交的錄音相同；請核對並只提供需救援的複本"
	case "missing recording for recovery marker":
		return "中斷錄音標記缺少相符的 WAV 複本"
	case "invalid recovery directory", "expected regular copy", "invalid recovery file", "invalid recovery marker", "copy changed during import":
		return "音檔或中斷救援複本無效或已變更"
	default:
		return "匯入失敗，請檢查快照、素材與儲存空間"
	}
}

// A standalone export (including WAL contents checkpointed by its producer) is
// opened read-only. Rollback consists of selecting the previous profile.
func importCopy(copyPath, dest, media, recovery string) error {
	_, err := importProfile(context.Background(), copyPath, dest, media, recovery, nil)
	return err
}

type importReport struct {
	MissingRows    int64 `json:"missingRows"`
	History        int64 `json:"history"`
	Words          int64 `json:"words"`
	Settings       int64 `json:"settings"`
	AudioFiles     int64 `json:"audioFiles"`
	Rescued        int64 `json:"rescued"`
	Reclaimed      bool  `json:"reclaimed"`
	CleanupWarning bool  `json:"cleanupWarning"`
}

func importProfile(ctx context.Context, copyPath, dest, media, recovery string, progress func(int64)) (report importReport, err error) {
	return importWithOptions(ctx, copyPath, dest, media, recovery, importOptions{progress: progress})
}

type importOptions struct {
	allowMissing bool
	progress     func(int64)
}

func importWithOptions(ctx context.Context, copyPath, dest, media, recovery string, opts importOptions) (report importReport, err error) {
	defer func() {
		if err != nil && ctx.Err() != nil {
			err = errors.Join(err, ctx.Err())
		}
	}()
	if filepath.Ext(copyPath) != ".snapshot" {
		return report, errors.New("expected standalone .snapshot export")
	}
	path, e := filepath.Abs(copyPath)
	if e != nil {
		return report, e
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, e := os.Lstat(path + suffix); !errors.Is(e, os.ErrNotExist) {
			return report, errors.New("snapshot has sidecars")
		}
	}
	info, e := os.Lstat(path)
	if e != nil || !info.Mode().IsRegular() {
		return report, errors.New("invalid snapshot")
	}
	source, e := sql.Open("sqlite3", dbURI(path, "immutable=1&mode=ro"))
	if e != nil {
		return report, e
	}
	defer source.Close()
	var check string
	if e = source.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&check); e != nil || check != "ok" {
		return report, errors.New("invalid snapshot integrity")
	}
	for _, table := range []string{"transcriptions", "settings", "dictionary"} {
		var n int
		if e = source.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&n); e != nil || n != 1 {
			return report, errors.New("unexpected snapshot schema")
		}
	}
	if dest == "" {
		return report, errors.New("destination must be new")
	}
	dest, e = filepath.Abs(dest)
	if e != nil {
		return report, e
	}
	parent, e := filepath.EvalSymlinks(filepath.Dir(dest))
	if e != nil {
		return report, e
	}
	published := filepath.Join(parent, filepath.Base(dest))
	for dir := parent; ; dir = filepath.Dir(dir) {
		for _, db := range []string{"transcriptions.db", "candidate.sqlite3"} {
			if _, statErr := os.Lstat(filepath.Join(dir, db)); statErr == nil {
				return report, errors.New("destination inside existing profile")
			} else if !errors.Is(statErr, os.ErrNotExist) {
				return report, statErr
			}
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	if _, e = os.Lstat(published); !errors.Is(e, os.ErrNotExist) {
		return report, errors.New("destination must be new")
	}
	stage, e := beginImportStage(parent, published)
	if e != nil {
		return report, e
	}
	tmp := stage.path
	report.Reclaimed = stage.reclaimed
	moved := false
	defer func() {
		if cleanup := stage.cleanup(moved); cleanup != nil {
			if moved {
				report.CleanupWarning = true
			} else {
				err = errors.Join(err, errImportCleanup, cleanup)
			}
		}
	}()
	if _, e = source.ExecContext(ctx, "VACUUM INTO ?", filepath.Join(tmp, "candidate.sqlite3")); e != nil {
		return report, e
	}
	s, e := openStore(tmp)
	if e != nil {
		return report, e
	}
	defer s.Close()
	if e = prepareImportedSchema(ctx, s); e != nil {
		return report, e
	}
	if e = s.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&check); e != nil || check != "ok" {
		return report, errors.New("import validation failed")
	}
	var before int64
	if e = s.QueryRowContext(ctx, "SELECT count(*) FROM transcriptions").Scan(&before); e != nil {
		return report, e
	}
	if e = s.importAudio(ctx, media, dest, opts, &report); e != nil {
		return report, e
	}
	if e = s.importRecovery(ctx, recovery, dest); e != nil {
		return report, e
	}
	if e = s.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM transcriptions),(SELECT count(*) FROM dictionary),(SELECT count(*) FROM settings),(SELECT count(DISTINCT audio_path) FROM transcriptions WHERE audio_path IS NOT NULL AND audio_path<>'')`).Scan(&report.History, &report.Words, &report.Settings, &report.AudioFiles); e != nil {
		return report, e
	}
	report.Rescued = report.History - before
	if e = s.Close(); e != nil {
		return report, e
	}
	if e = ctx.Err(); e != nil {
		return report, e
	}
	err = publishNewPath(tmp, published)
	moved = err == nil
	return report, err
}

// Earlier exports may omit optional transcription columns. Only extend the
// staged database. Reject missing identity/setting fields before publishing.
func prepareImportedSchema(ctx context.Context, s *store) error {
	for _, query := range []string{
		"SELECT id,text,created_at,updated_at FROM transcriptions LIMIT 0",
		"SELECT key,value,updated_at FROM settings LIMIT 0",
		"SELECT id,original,replacement,category,enabled FROM dictionary LIMIT 0",
		"SELECT job_id,transcription_id FROM recording_commits LIMIT 0",
		"SELECT job_id FROM recording_discards LIMIT 0",
	} {
		rows, err := s.QueryContext(ctx, query)
		if err != nil {
			return errors.New("unexpected snapshot schema")
		}
		if err = rows.Close(); err != nil {
			return err
		}
	}
	for _, col := range []struct{ name, kind string }{
		{"raw_text", "TEXT"}, {"processed_text", "TEXT"}, {"confidence", "REAL"}, {"language", "TEXT"}, {"duration", "REAL"}, {"file_size", "INTEGER"}, {"audio_path", "TEXT"},
	} {
		var count int
		if err := s.QueryRowContext(ctx, "SELECT count(*) FROM pragma_table_info('transcriptions') WHERE name=? COLLATE NOCASE", col.name).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			if _, err := s.ExecContext(ctx, "ALTER TABLE transcriptions ADD COLUMN "+col.name+" "+col.kind); err != nil {
				return err
			}
		}
	}
	return nil
}
