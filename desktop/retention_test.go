package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func retentionFixture(t *testing.T, s *store, mtime time.Time, committed bool) string {
	t.Helper()
	id := uid()
	p, err := newSpool(s.root, id)
	mustOK(t, err)
	for i := 0; i < 16; i++ {
		mustOK(t, p.append(make([]byte, 3200)))
	}
	if committed {
		mustOK(t, p.seal())
		_, err = s.commit(context.Background(), id, "原文", "定稿", p.path, p.bytes)
		mustOK(t, err)
	}
	mustOK(t, p.close())
	mustOK(t, os.Chtimes(p.path, mtime, mtime))
	return p.path
}
func TestAudioRetentionPreservesReceiptsAndRecovery(t *testing.T) {
	s := testStore(t)
	now := time.Now().Truncate(time.Second)
	expired := retentionFixture(t, s, now.Add(-30*24*time.Hour-time.Second), true)
	boundary := retentionFixture(t, s, now.Add(-30*24*time.Hour), true)
	pending := retentionFixture(t, s, now.Add(-60*24*time.Hour), false)
	unmanaged := filepath.Join(s.root, "audio", "unmanaged.wav")
	mustOK(t, os.WriteFile(unmanaged, []byte("fixture"), 0600))
	mustOK(t, os.Chtimes(unmanaged, now.AddDate(-1, 0, 0), now.AddDate(-1, 0, 0)))
	archive := filepath.Join(s.root, "imported-audio", uid()+".wav")
	mustOK(t, os.Mkdir(filepath.Dir(archive), 0700))
	mustOK(t, os.WriteFile(archive, []byte("fixture"), 0600))
	mustOK(t, os.Chtimes(archive, now.AddDate(-1, 0, 0), now.AddDate(-1, 0, 0)))
	mustOK(t, s.set("save_audio", false)) // The v2 startup policy also applies to previously saved recordings.
	policy := s.beginRetention(now)
	mustOK(t, s.recoverWithRetention(policy))
	if policy.days != 30 || policy.Removed != 1 || policy.Failed != 0 || policy.Invalid {
		t.Fatal("wrong cutoff or action count")
	}
	if _, err := os.Stat(expired); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("expired recording still present")
	}
	for _, path := range []string{boundary, pending, unmanaged, archive} {
		_, err := os.Stat(path)
		mustOK(t, err)
	}
	if count(t, s, "SELECT count(*) FROM recording_commits") != 3 || count(t, s, "SELECT count(*) FROM transcriptions WHERE text='定稿' AND raw_text='原文'") != 2 {
		t.Fatal("history or rescue lost")
	}
	policy = s.beginRetention(now)
	mustOK(t, s.recoverWithRetention(policy))
	if policy.Removed != 0 || count(t, s, "SELECT count(*) FROM transcriptions") != 3 {
		t.Fatal("repeat maintenance changed state")
	}
}
func TestAudioRetentionSettingContract(t *testing.T) {
	s := testStore(t)
	for _, input := range []struct {
		stored any
		want   float64
	}{{0, 0}, {7, 7}, {"90", 90}, {nil, 0}, {"", 0}, {-1, 0}, {7.5, 7.5}} {
		mustOK(t, s.set("audio_retention_days", input.stored))
		got, err := s.retentionDays()
		mustOK(t, err)
		if got != input.want {
			t.Fatal("stored retention value changed")
		}
	}
	old := retentionFixture(t, s, time.Now().AddDate(-2, 0, 0), true)
	for _, v := range []any{0, "unknown", true, "1_0"} {
		mustOK(t, s.set("audio_retention_days", v))
		policy := s.beginRetention(time.Now())
		mustOK(t, s.recoverWithRetention(policy))
		if policy.Removed != 0 || policy.Invalid != (v != 0) {
			t.Fatal("unexpected handling of invalid or unlimited retention")
		}
		_, err := os.Stat(old)
		mustOK(t, err)
	}
	for _, n := range []int{0, 7, 30, 90} {
		mustOK(t, s.setRetentionDays(n))
	}
	if s.setRetentionDays(1) == nil {
		t.Fatal("unsupported UI value saved")
	}
	got, err := s.retentionDays()
	mustOK(t, err)
	if got != 90 {
		t.Fatal("failed save changed policy")
	}
}
func TestImportMissingMediaRequiresChoice(t *testing.T) {
	s := testStore(t)
	dir := t.TempDir()
	media := filepath.Join(dir, "copies")
	mustOK(t, os.Mkdir(media, 0700))
	for _, name := range []string{"keep.wav", "gone.wav", "gone.wav"} {
		_, err := s.commit(context.Background(), uid(), "原文", "定稿", "/original/audio/"+name, 64000)
		mustOK(t, err)
	}
	mustOK(t, os.WriteFile(filepath.Join(media, "keep.wav"), append(header(64000), make([]byte, 64000)...), 0600))
	snap := filepath.Join(dir, "v2.snapshot")
	_, err := s.Exec("VACUUM INTO ?", snap)
	mustOK(t, err)
	initial, err := os.ReadFile(snap)
	mustOK(t, err)
	target := filepath.Join(dir, "candidate")
	if _, err = importProfile(context.Background(), snap, target, media, "", nil); err == nil {
		t.Fatal("implicitly ignored missing audio")
	}
	if _, err = os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("incomplete destination published")
	}
	report, err := importWithOptions(context.Background(), snap, target, media, "", importOptions{allowMissing: true})
	mustOK(t, err)
	if report.MissingRows != 2 || report.AudioFiles != 1 || report.History != 3 {
		t.Fatal("wrong missing media counts")
	}
	dest, err := openStore(target)
	mustOK(t, err)
	defer dest.Close()
	if count(t, dest, "SELECT count(*) FROM transcriptions WHERE audio_path IS NULL AND raw_text='原文' AND text='定稿'") != 2 || count(t, dest, "SELECT count(*) FROM recording_commits") != 3 {
		t.Fatal("lost copied rows or receipts")
	}
	report, err = importWithOptions(context.Background(), snap, filepath.Join(dir, "text-only"), "", "", importOptions{allowMissing: true})
	mustOK(t, err)
	if report.MissingRows != 3 || report.AudioFiles != 0 {
		t.Fatal("wrong text-only report")
	}
	after, err := os.ReadFile(snap)
	mustOK(t, err)
	if sha256.Sum256(initial) != sha256.Sum256(after) {
		t.Fatal("changed source snapshot")
	}
}

func TestRetentionSpansDirectoryBatches(t *testing.T) {
	s := testStore(t)
	now := time.Now()
	old := now.AddDate(0, -2, 0)
	root := filepath.Join(s.root, "audio")
	mustOK(t, os.Mkdir(root, 0700))
	tx, err := s.Begin()
	mustOK(t, err)
	defer tx.Rollback()
	const total = 300
	for i := 1; i <= total; i++ {
		id := uid()
		path := filepath.Join(root, id+".wav")
		mustOK(t, os.WriteFile(path, header(0), 0600))
		mustOK(t, os.Chtimes(path, old, old))
		_, err = tx.Exec("INSERT INTO transcriptions(id,text,audio_path) VALUES(?,'fixture',?)", i, path)
		mustOK(t, err)
		_, err = tx.Exec("INSERT INTO recording_commits VALUES(?,?)", id, i)
		mustOK(t, err)
	}
	mustOK(t, tx.Commit())
	policy := s.beginRetention(now)
	mustOK(t, s.recoverWithRetention(policy))
	remaining, err := os.ReadDir(root)
	mustOK(t, err)
	if len(remaining) != 0 || policy.Removed != total || count(t, s, "SELECT count(*) FROM recording_commits") != total {
		t.Fatal("partial directory traversal")
	}
}

func TestMovedCaptureIsNotPublishedUnderOldPath(t *testing.T) {
	root := t.TempDir()
	p, err := newSpool(root, uid())
	mustOK(t, err)
	defer p.close()
	mustOK(t, p.append(make([]byte, 3200)))
	mustOK(t, p.seal())
	mustOK(t, p.verifyLocation(root))
	moved := filepath.Join(root, "moved.wav")
	mustOK(t, os.Rename(p.path, moved))
	if err = p.verifyLocation(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("published stale media reference")
	}
	if err = p.discard(); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing local recording not reported")
	}
	info, err := os.Stat(moved)
	mustOK(t, err)
	if info.Size() != 3244 {
		t.Fatal("changed moved recording")
	}
}
