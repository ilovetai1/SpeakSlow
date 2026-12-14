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
	"testing"
)

func testStore(t *testing.T) *store {
	t.Helper()
	s, e := openStore(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close() })
	return s
}
func mustOK(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func count(t *testing.T, s *store, q string) int {
	t.Helper()
	var n int
	mustOK(t, s.QueryRow(q).Scan(&n))
	return n
}
func TestHistoryReceiptRollbackAndReplay(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	id := uid()
	_, e := s.Exec("CREATE TRIGGER fail_receipt BEFORE INSERT ON recording_commits BEGIN SELECT RAISE(ABORT,'injected receipt failure'); END")
	mustOK(t, e)
	if _, e = s.commit(ctx, id, "原文", "定稿", "", 6400); e == nil {
		t.Fatal("injected failure succeeded")
	}
	if count(t, s, "SELECT count(*) FROM transcriptions") != 0 {
		t.Fatal("orphaned history")
	}
	_, e = s.Exec("DROP TRIGGER fail_receipt")
	mustOK(t, e)
	for i := 0; i < 2; i++ {
		fresh, e := s.commit(ctx, id, "原文", "定稿", "", 6400)
		mustOK(t, e)
		if fresh != (i == 0) {
			t.Fatal("incorrect delivery ownership")
		}
	}
	if count(t, s, "SELECT count(*) FROM transcriptions WHERE text='定稿' AND raw_text='原文' AND audio_path IS NULL") != 1 {
		t.Fatal("history contract")
	}
}
func TestRecoveryAndDurableCancel(t *testing.T) {
	s := testStore(t)
	for i := 0; i < 2; i++ {
		id := uid()
		p, e := newSpool(s.root, id)
		mustOK(t, e)
		for n := 0; n < 20; n++ {
			mustOK(t, p.append(make([]byte, 3200)))
		}
		if i == 0 {
			_, e = s.Exec("INSERT INTO recording_discards VALUES(?)", id)
			mustOK(t, e)
			if _, e = s.commit(context.Background(), id, "a", "a", "", 64000); !errors.Is(e, errDiscard) {
				t.Fatal("discard was committed")
			}
		}
		mustOK(t, p.close())
	}
	mustOK(t, s.recover())
	mustOK(t, s.recover())
	if count(t, s, "SELECT COUNT(*) FROM transcriptions WHERE raw_text='' AND duration=2") != 1 {
		t.Fatal("unexpected recovered history")
	}
	paths, e := filepath.Glob(filepath.Join(s.root, "audio", "*.wav"))
	mustOK(t, e)
	if len(paths) != 1 {
		t.Fatal("unexpected surviving recordings")
	}
	data, e := os.ReadFile(paths[0])
	mustOK(t, e)
	if !bytes.Equal(data[:44], header(64000)) || len(data) != 64044 {
		t.Fatal("invalid recovered WAV")
	}
}
func TestImportRollbackAndDictionary(t *testing.T) {
	s := testStore(t)
	mustOK(t, s.set("save_audio", false))
	_, e := s.Exec("INSERT INTO dictionary(original,replacement) VALUES('go lang','Go'),('lang','語言')")
	mustOK(t, e)
	_, e = s.commit(context.Background(), uid(), "raw", "final", "", 32000)
	mustOK(t, e)
	dir := t.TempDir()
	source := filepath.Join(dir, "legacy.snapshot")
	_, e = s.Exec("VACUUM INTO ?", source)
	mustOK(t, e)
	original, e := os.ReadFile(source)
	mustOK(t, e)
	sum := sha256.Sum256(original)
	dest := filepath.Join(dir, "candidate")
	mustOK(t, importCopy(source, dest, "", ""))
	if importCopy(source, dest, "", "") == nil {
		t.Fatal("overwrote existing profile")
	}
	v3, e := openStore(dest)
	mustOK(t, e)
	defer v3.Close()
	o, e := v3.options()
	mustOK(t, e)
	if o.save || !o.paste {
		t.Fatal("lost settings")
	}
	converted, e := v3.applyDictionary("Go Lang")
	mustOK(t, e)
	if converted != "Go" {
		t.Fatal("dictionary precedence")
	}
	mustOK(t, v3.set("save_audio", true))
	after, e := os.ReadFile(source)
	mustOK(t, e)
	if sha256.Sum256(after) != sum {
		t.Fatal("source changed")
	}
	old, e := s.options()
	mustOK(t, e)
	if old.save || count(t, s, "SELECT count(*) FROM transcriptions") != 1 {
		t.Fatal("rollback profile altered")
	}
}
func TestPCM30MinutesIncremental(t *testing.T) {
	p, e := newSpool(t.TempDir(), uid())
	mustOK(t, e)
	defer p.close()
	b := make([]byte, 3200)
	for n := 0; n < 18000; n++ {
		mustOK(t, p.append(b))
	}
	mustOK(t, p.seal())
	_, e = p.file.Seek(0, io.SeekStart)
	mustOK(t, e)
	r, e := wavPCM(p.file)
	mustOK(t, e)
	n, e := io.Copy(io.Discard, r)
	mustOK(t, e)
	if n != 57600000 {
		t.Fatal(n)
	}
	t.Logf("accelerated_pcm_bytes=%d packets=18000", n)
}
func TestFailedDiskWrite(t *testing.T) {
	p, e := newSpool(t.TempDir(), uid())
	mustOK(t, e)
	mustOK(t, p.file.Close())
	if p.append(make([]byte, 3200)) == nil || p.seal() == nil {
		t.Fatal("closed disk accepted audio")
	}
}
func TestRevisionBoundaries(t *testing.T) {
	a := appleEngine{id: "test"}
	for _, r := range []string{
		`{"sessionId":"test","start":0,"end":2,"text":"a","finalizedThrough":0}`,
		`{"sessionId":"test","start":0.1,"end":1.8,"text":"b","finalizedThrough":1.8}`,
	} {
		var m speechMessage
		mustOK(t, json.Unmarshal([]byte(r), &m))
		mustOK(t, a.update(m))
	}
	if a.transcript() != "b" {
		t.Fatal("overlapping revisions duplicated")
	}
	var late speechMessage
	mustOK(t, json.Unmarshal([]byte(`{"sessionId":"test","start":0.1,"end":1.8,"text":"late","finalizedThrough":1.8}`), &late))
	if a.update(late) == nil || a.transcript() != "b" {
		t.Fatal("revision after watermark")
	}
}

func TestImportAudioCopiesAreIndependent(t *testing.T) {
	s := testStore(t)
	_, e := s.commit(context.Background(), uid(), "原文", "定稿", "C:\\old\\rec.wav", 6400)
	mustOK(t, e)
	d := t.TempDir()
	src := filepath.Join(d, "v2.snapshot")
	_, e = s.Exec("VACUUM INTO ?", src)
	mustOK(t, e)
	dst := filepath.Join(d, "new")
	if importCopy(src, dst, d, "") == nil {
		t.Fatal("published incomplete import")
	}
	if _, e = os.Stat(dst); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("partial profile visible")
	}
	media := append(header(6400), make([]byte, 6400)...)
	mustOK(t, os.WriteFile(filepath.Join(d, "rec.wav"), media, 0600))
	mustOK(t, importCopy(src, dst, d, ""))
	v3, e := openStore(dst)
	mustOK(t, e)
	defer v3.Close()
	var path string
	mustOK(t, v3.QueryRow("SELECT audio_path FROM transcriptions").Scan(&path))
	if filepath.Dir(path) != filepath.Join(dst, "imported-audio") {
		t.Fatal("unsandboxed media reference")
	}
	b, e := os.ReadFile(path)
	mustOK(t, e)
	if !bytes.Equal(media, b) {
		t.Fatal("lost media")
	}
}

func TestRejectLiveOrForeignProfile(t *testing.T) {
	root := t.TempDir()
	mustOK(t, checkProfile(root))
	mustOK(t, os.Mkdir(filepath.Join(root, "audio"), 0700))
	if checkProfile(root) == nil {
		t.Fatal("accepted unrelated audio directory")
	}
	mustOK(t, os.WriteFile(filepath.Join(root, "transcriptions.db"), []byte("stand-in"), 0600))
	mustOK(t, os.WriteFile(filepath.Join(root, "candidate.sqlite3"), nil, 0600))
	if checkProfile(root) == nil {
		t.Fatal("accepted v2 profile")
	}
}

func TestPCMCapIncludesUnacknowledgedConsumers(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	p := newPCM(ctx, cancel)
	defer p.close()
	b := make([]byte, 3200)
	for n := 0; n < 20; n++ {
		p.push(b)
	}
	n, e := p.Read(b)
	mustOK(t, e)
	if n != len(b) {
		t.Fatal("partial read")
	}
	// Simulate a slow helper before the reader can request the next packet.
	p.push([]byte{0, 0})
	if context.Cause(ctx) == nil || context.Cause(ctx).Error() != "audio_backpressure" {
		t.Fatal("in-flight packet escaped cap")
	}
}
func TestPCMFlushOrder(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	p := newPCM(ctx, cancel)
	for i := 0; i < 20; i++ {
		p.push([]byte{byte(i), 0})
	}
	p.close()
	p.close()
	b, e := io.ReadAll(p)
	mustOK(t, e)
	for i := 0; i < 20; i++ {
		if b[2*i] != byte(i) {
			t.Fatal("order changed")
		}
	}
}

func TestImportInterruptedCopies(t *testing.T) {
	s := testStore(t)
	dir := t.TempDir()
	pending := filepath.Join(dir, "recordings")
	mustOK(t, os.Mkdir(pending, 0700))
	b := make([]byte, 64001)
	mustOK(t, os.WriteFile(filepath.Join(dir, ".recovery.pcm"), b, 0600))
	for _, id := range []string{"stop", "cancel", "already-saved"} {
		discard := "false"
		if id == "cancel" {
			discard = "true"
		}
		mustOK(t, os.WriteFile(filepath.Join(pending, id+".json"), []byte(`{"id":"`+id+`","discard":`+discard+`}`), 0600))
		mustOK(t, os.WriteFile(filepath.Join(pending, id+".wav.part"), append(header(0), b...), 0600))
	}
	_, e := s.commit(context.Background(), "already-saved", "old", "old", "", 64000)
	mustOK(t, e)
	snapshot := filepath.Join(dir, "v2.snapshot")
	_, e = s.Exec("VACUUM INTO ?", snapshot)
	mustOK(t, e)
	dest := filepath.Join(dir, "new")
	mustOK(t, importCopy(snapshot, dest, "", dir))
	v3, e := openStore(dest)
	mustOK(t, e)
	defer v3.Close()
	if count(t, v3, "SELECT count(*) FROM transcriptions") != 3 || count(t, v3, "SELECT count(*) FROM transcriptions WHERE raw_text='' AND file_size=64044") != 2 {
		t.Fatal("incorrect recovery count")
	}
	original, e := os.ReadFile(filepath.Join(dir, ".recovery.pcm"))
	mustOK(t, e)
	if !bytes.Equal(original, b) {
		t.Fatal("changed source")
	}
}
