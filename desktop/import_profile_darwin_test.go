package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImportCannotReplaceLateEmptyDirectory(t *testing.T) {
	parent := t.TempDir()
	staging, dest := filepath.Join(parent, "staging"), filepath.Join(parent, "late")
	mustOK(t, os.Mkdir(staging, 0700))
	mustOK(t, os.WriteFile(filepath.Join(staging, "fixture"), []byte("candidate"), 0600))
	mustOK(t, os.Mkdir(dest, 0700))
	before, err := os.Stat(dest)
	mustOK(t, err)
	if err = publishNewPath(staging, dest); !errors.Is(err, os.ErrExist) {
		t.Fatal("published over existing empty directory")
	}
	after, err := os.Stat(dest)
	mustOK(t, err)
	rows, err := os.ReadDir(dest)
	mustOK(t, err)
	if !os.SameFile(before, after) || len(rows) != 0 {
		t.Fatal("changed destination")
	}
}

func TestConcurrentImportsAndCancellation(t *testing.T) {
	s := testStore(t)
	dir := t.TempDir()
	snapshot := filepath.Join(dir, "history.snapshot")
	_, err := s.Exec("VACUUM INTO ?", snapshot)
	mustOK(t, err)
	dest := filepath.Join(dir, "new")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = importProfile(ctx, snapshot, dest, "", "", nil); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled import reported success")
	}
	if _, err = os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cancelled import visible")
	}
	if _, err = importProfile(context.Background(), snapshot, filepath.Join(s.root, "nested"), "", "", nil); err == nil {
		t.Fatal("published beneath active profile")
	}
	start := make(chan struct{})
	done := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			_, err := importProfile(context.Background(), snapshot, dest, "", "", nil)
			done <- err
		}()
	}
	close(start)
	winners := 0
	for i := 0; i < 2; i++ {
		if <-done == nil {
			winners++
		}
	}
	if winners != 1 {
		t.Fatal("expected one published profile")
	}
	debris, err := filepath.Glob(filepath.Join(dir, ".v3-import-*"))
	mustOK(t, err)
	if len(debris) != 0 {
		t.Fatal("left staging directories")
	}
}

func TestLegacyPCMReceiptAmbiguity(t *testing.T) {
	s := testStore(t)
	stage := t.TempDir()
	media := filepath.Join(stage, "media")
	rescue := filepath.Join(stage, "recovery")
	mustOK(t, os.Mkdir(media, 0700))
	mustOK(t, os.Mkdir(rescue, 0700))
	payload := bytes.Repeat([]byte{7, 9}, 32000)
	id := "legacy-" + strings.Repeat("a", 64)
	name := "rec_" + id + ".wav"
	mustOK(t, os.WriteFile(filepath.Join(media, name), append(header(int64(len(payload))), payload...), 0600))
	_, err := s.commit(context.Background(), id, "", "先前已救援", "/legacy/audio/"+name, int64(len(payload)))
	mustOK(t, err)
	snapshot := filepath.Join(stage, "seed.snapshot")
	_, err = s.Exec("VACUUM INTO ?", snapshot)
	mustOK(t, err)
	pcm := filepath.Join(rescue, ".recovery.pcm")
	mustOK(t, os.WriteFile(pcm, append(append([]byte{}, payload...), 123), 0600))
	dest := filepath.Join(stage, "candidate")
	if _, err = importProfile(context.Background(), snapshot, dest, media, rescue, nil); err == nil || !strings.Contains(err.Error(), "matches committed audio") {
		t.Fatal("ambiguous rescue published")
	}
	if _, err = os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("partial profile visible")
	}
	payload[0]++
	mustOK(t, os.WriteFile(pcm, payload, 0600))
	report, err := importProfile(context.Background(), snapshot, dest, media, rescue, nil)
	mustOK(t, err)
	if report.History != 2 || report.Rescued != 1 || report.AudioFiles != 2 {
		t.Fatal("wrong recovery count")
	}
	copy, err := os.ReadFile(pcm)
	mustOK(t, err)
	if sha256.Sum256(copy) != sha256.Sum256(payload) {
		t.Fatal("changed source")
	}
}

// v2 can exit between writing its legacy receipt and unlinking .recovery.pcm.
// An expired WAV must not make that PCM appear to be a second recording.
func TestLegacyRecoveryWithExpiredMedia(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	stage := t.TempDir()
	rescue := filepath.Join(stage, "rescue")
	mustOK(t, os.Mkdir(rescue, 0700))
	id := "legacy-" + strings.Repeat("b", 64)
	const pcmSize = 64000
	_, err := s.commit(ctx, id, "", "已救援", "/original/audio/rec_"+id+".wav", pcmSize)
	mustOK(t, err)
	pcm := filepath.Join(rescue, ".recovery.pcm")
	mustOK(t, os.WriteFile(pcm, make([]byte, pcmSize), 0600))
	for _, size := range []int{pcmSize + 44, 0, pcmSize + 44 + 32000} {
		_, err = s.Exec("UPDATE transcriptions SET file_size=?", size)
		mustOK(t, err)
		run := t.TempDir()
		snap, dest := filepath.Join(run, "old.snapshot"), filepath.Join(run, "imported")
		_, err = s.Exec("VACUUM INTO ?", snap)
		mustOK(t, err)
		report, err := importWithOptions(ctx, snap, dest, "", rescue, importOptions{allowMissing: true})
		if size == pcmSize+44+32000 {
			mustOK(t, err)
			if report.Rescued != 1 || report.History != 2 || report.MissingRows != 1 {
				t.Fatal("distinct recovery did not preserve both recordings")
			}
			continue
		}
		if !errors.Is(err, errUnverifiableLegacyPCM) {
			t.Fatal("did not explain ambiguous legacy receipt")
		}
		if _, err = os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("ambiguous recovery published")
		}
		report, err = importWithOptions(ctx, snap, dest, "", "", importOptions{allowMissing: true})
		mustOK(t, err)
		if report.History != 1 || report.Rescued != 0 || report.MissingRows != 1 {
			t.Fatal("retry duplicated legacy recording")
		}
	}
}

func TestOpenImportedRecordingViaProfileAlias(t *testing.T) {
	s := testStore(t)
	parent := t.TempDir()
	alias := filepath.Join(parent, "alias")
	mustOK(t, os.Symlink(s.root, alias))
	mustOK(t, os.MkdirAll(filepath.Join(s.root, "imported-audio"), 0700))
	mustOK(t, os.WriteFile(filepath.Join(s.root, "imported-audio", "sample"), []byte("copied"), 0600))
	f, err := s.openRecording(filepath.Join(alias, "imported-audio", "sample"))
	mustOK(t, err)
	defer f.Close()
	data, err := io.ReadAll(f)
	mustOK(t, err)
	if string(data) != "copied" {
		t.Fatal("wrong recording")
	}
}

func TestCancelStagedMediaThenRetry(t *testing.T) {
	s := testStore(t)
	folder := t.TempDir()
	snapshot := filepath.Join(folder, "v2.snapshot")
	dest := filepath.Join(folder, "new")
	for _, name := range []string{"clip-a.wav", "clip-a.wav", "clip-b.wav"} {
		_, err := s.commit(context.Background(), uid(), "測試", "測試", "/v2/audio/"+name, 48000)
		mustOK(t, err)
		mustOK(t, os.WriteFile(filepath.Join(folder, name), append(header(48000), make([]byte, 48000)...), 0600))
	}
	_, err := s.Exec("VACUUM INTO ?", snapshot)
	mustOK(t, err)
	before, err := os.ReadFile(snapshot)
	mustOK(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var first int64
	_, err = importProfile(ctx, snapshot, dest, folder, "", func(n int64) { first = n; cancel() })
	if !errors.Is(err, context.Canceled) || first != 1 {
		t.Fatal("did not cancel after copying one staged file")
	}
	if _, err = os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("partial import published")
	}
	stages, err := filepath.Glob(filepath.Join(folder, ".v3-import-*"))
	mustOK(t, err)
	if len(stages) != 0 {
		t.Fatal("cancelled media left staging debris")
	}
	report, err := importProfile(context.Background(), snapshot, dest, folder, "", nil)
	mustOK(t, err)
	if report.AudioFiles != 2 || report.History != 3 {
		t.Fatal("shared media duplicated or lost")
	}
	after, err := os.ReadFile(snapshot)
	mustOK(t, err)
	if !bytes.Equal(before, after) {
		t.Fatal("modified snapshot")
	}
}

func TestMissingRecoveryWAVFailsBeforePublication(t *testing.T) {
	s := testStore(t)
	folder := t.TempDir()
	snap := filepath.Join(folder, "v2.snapshot")
	_, err := s.Exec("VACUUM INTO ?", snap)
	mustOK(t, err)
	dir := filepath.Join(folder, "recordings")
	mustOK(t, os.Mkdir(dir, 0700))
	mustOK(t, os.WriteFile(filepath.Join(dir, "unfinished.json"), []byte(`{"id":"unfinished"}`), 0600))
	dest := filepath.Join(folder, "new")
	_, err = importProfile(context.Background(), snap, dest, "", folder, nil)
	if err == nil || err.Error() != "missing recording for recovery marker" {
		t.Fatal("accepted incomplete recovery copies")
	}
	if _, err = os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("incomplete recovery published")
	}
}

func TestImportWorkspaceOwnership(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	mustOK(t, err)
	dest := filepath.Join(parent, "new")
	first, err := beginImportStage(parent, dest)
	mustOK(t, err)
	if _, err = beginImportStage(parent, dest); !errors.Is(err, errImportBusy) {
		t.Fatal("active import lease was not respected")
	}
	claim := filepath.Dir(first.path)
	mustOK(t, first.cleanup(false))
	mustOK(t, os.Mkdir(claim, 0700))
	sentinel := filepath.Join(claim, "unrelated")
	mustOK(t, os.WriteFile(sentinel, []byte("keep"), 0600))
	next, err := beginImportStage(parent, dest)
	mustOK(t, err)
	if next.reclaimed || filepath.Dir(next.path) == claim {
		t.Fatal("used a foreign staging directory")
	}
	mustOK(t, next.cleanup(false))
	data, err := os.ReadFile(sentinel)
	mustOK(t, err)
	if string(data) != "keep" {
		t.Fatal("foreign contents changed")
	}
}
