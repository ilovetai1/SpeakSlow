package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestFileFailureReportsUnsealedRecovery(t *testing.T) {
	err := errors.Join(errTruncatedWAV, errRecoverySync, syscall.ENOSPC)
	if fileErrorText(err) != "救援音檔寫入失敗" {
		t.Fatal("source error concealed recovery failure")
	}
}

// Only use the dedicated small mounted image made by test-mac-disk-full.sh.
func smallTestVolume(t *testing.T) string {
	t.Helper()
	mount := os.Getenv("SPEAKSLOW_TEST_SMALL_VOLUME")
	if mount == "" {
		t.Skip("requires private capacity-limited test image")
	}
	var volume syscall.Statfs_t
	mustOK(t, syscall.Statfs(mount, &volume))
	var here, parent syscall.Stat_t
	mustOK(t, syscall.Stat(mount, &here))
	mustOK(t, syscall.Stat(filepath.Dir(mount), &parent))
	if here.Dev == parent.Dev || uint64(volume.Bsize)*volume.Blocks > 64<<20 {
		t.Fatal("expected a dedicated <=64 MiB volume")
	}
	return mount
}
func TestDiskFullRecoversOnlyPersistedPCM(t *testing.T) {
	dir, e := os.MkdirTemp(smallTestVolume(t), "case-")
	mustOK(t, e)
	defer os.RemoveAll(dir)
	s, e := openStore(dir)
	mustOK(t, e)
	defer s.Close()
	reserve := filepath.Join(dir, "reserve")
	mustOK(t, os.WriteFile(reserve, make([]byte, 2<<20), 0600))
	p, e := newSpool(dir, uid())
	mustOK(t, e)
	chunk := make([]byte, 3200)
	for i := 0; i < 25000; i++ {
		e = p.append(chunk)
		if e != nil {
			break
		}
	}
	if !errors.Is(e, syscall.ENOSPC) {
		t.Fatalf("expected ENOSPC, got %T", e)
	}
	mustOK(t, p.close())
	mustOK(t, os.Remove(reserve))
	mustOK(t, s.recover())
	mustOK(t, s.recover())
	if count(t, s, "SELECT COUNT(*) FROM transcriptions WHERE raw_text=''") != 1 {
		t.Fatal("recovery duplicated or dropped the row")
	}
	f, e := os.Open(p.path)
	mustOK(t, e)
	defer f.Close()
	var h [44]byte
	_, e = io.ReadFull(f, h[:])
	mustOK(t, e)
	stat, e := f.Stat()
	mustOK(t, e)
	if !bytes.Equal(h[:], header(stat.Size()-44)) || stat.Size() <= 48044 {
		t.Fatal("repaired WAV does not match persisted bytes")
	}
	t.Logf("disk_full_errno=ENOSPC recovered_pcm_bytes=%d history_rows=1", stat.Size()-44)
}

func TestDiskFullDuringQuitDrain(t *testing.T) {
	mount := smallTestVolume(t)
	resources := os.Getenv("SPEAKSLOW_TEST_APP_RESOURCES")
	if resources == "" {
		t.Skip("requires Apple Speech helper and assets")
	}
	dir, e := os.MkdirTemp(mount, "quit-")
	mustOK(t, e)
	defer os.RemoveAll(dir)
	s, e := openStore(dir)
	mustOK(t, e)
	defer s.Close()
	o, e := s.options()
	mustOK(t, e)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	mic := newPCM(ctx, cancel)
	id := uid()
	filler := filepath.Join(dir, "fill")
	ready := func() {
		f, e := os.OpenFile(filler, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		mustOK(t, e)
		b := make([]byte, 16384)
		for n := 0; n < 4097; n++ {
			if _, e = f.Write(b); e != nil {
				break
			}
		}
		mustOK(t, f.Close())
		if !errors.Is(e, syscall.ENOSPC) {
			t.Fatal("fixture volume did not fill")
		}
		for n := 0; n < 19; n++ {
			mic.push(b[:3200])
		}
		cancel(errShutdown)
	}
	_, e = s.run(ctx, resources, id, o, ready, mic)
	if !errors.Is(e, errRecoverySync) || !errors.Is(e, syscall.ENOSPC) {
		t.Fatalf("expected observable quit-drain ENOSPC; got %v", e)
	}
	mustOK(t, os.Remove(filler))
	if _, e = os.Stat(filepath.Join(dir, "audio", id+".wav")); e != nil {
		t.Fatal("removed incomplete recovery file")
	}
	if count(t, s, "SELECT COUNT(*) FROM transcriptions") != 0 {
		t.Fatal("partial drain was committed")
	}
	t.Log("quit_sync_failed=true error=ENOSPC history_rows=0")
}

func TestDiskFullImportLeavesOriginalAndDestinationIntact(t *testing.T) {
	mount := smallTestVolume(t)
	destDir, err := os.MkdirTemp(mount, "import-")
	mustOK(t, err)
	defer os.RemoveAll(destDir)
	s := testStore(t)
	dir := t.TempDir()
	media := filepath.Join(dir, "fixture.wav")
	f, err := os.Create(media)
	mustOK(t, err)
	// Nonzero pages force allocation even on hosts that optimize sparse copies.
	chunk := bytes.Repeat([]byte{73}, 64*1024)
	for i := 0; i < 640; i++ {
		_, err = f.Write(chunk)
		mustOK(t, err)
	}
	mustOK(t, f.Close())
	_, err = s.commit(context.Background(), uid(), "original", "final", "/v2/fixture.wav", 40*1024*1024-44)
	mustOK(t, err)
	snapshot := filepath.Join(dir, "seed.snapshot")
	_, err = s.Exec("VACUUM INTO ?", snapshot)
	mustOK(t, err)
	before, err := os.ReadFile(snapshot)
	mustOK(t, err)
	dest := filepath.Join(destDir, "new")
	_, err = importProfile(context.Background(), snapshot, dest, dir, "", nil)
	if !errors.Is(err, syscall.ENOSPC) {
		t.Fatal("expected actual ENOSPC")
	}
	entries, err := os.ReadDir(destDir)
	mustOK(t, err)
	after, err := os.ReadFile(snapshot)
	mustOK(t, err)
	if len(entries) != 0 || !bytes.Equal(before, after) || count(t, s, "SELECT count(*) FROM recording_commits") != 1 {
		t.Fatal("failed import altered source or published data")
	}
	t.Log("import_disk_full_errno=ENOSPC destination_entries=0 original_receipts=1")
}

func TestDiskFullQuitBaselineKeepsRecoverableWAV(t *testing.T) {
	root, err := os.MkdirTemp(smallTestVolume(t), "polish-quit-")
	mustOK(t, err)
	defer os.RemoveAll(root)
	s, err := openStore(root)
	mustOK(t, err)
	defer s.Close()
	id := uid()
	p, err := newSpool(root, id)
	mustOK(t, err)
	for range 20 {
		mustOK(t, p.append(make([]byte, 3200)))
	}
	mustOK(t, p.seal())
	mustOK(t, p.close())
	filler, err := os.CreateTemp(root, "filler-")
	mustOK(t, err)
	block := make([]byte, 64<<10)
	for range 2048 {
		if _, err = filler.Write(block); err != nil {
			break
		}
	}
	if !errors.Is(err, syscall.ENOSPC) {
		t.Fatal("expected ENOSPC on isolated volume")
	}
	mustOK(t, filler.Close())
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(errShutdown)
	text := strings.Repeat("合成", 8192)
	_, _, err = s.commitFinalization(ctx, id, text, text, "未採用", "", 64000, nil)
	if !errors.Is(err, errRecoverySync) {
		t.Fatal("disk-full quit was acknowledged")
	}
	mustOK(t, os.Remove(filler.Name()))
	if count(t, s, "SELECT count(*) FROM recording_commits") != 0 || count(t, s, "SELECT count(*) FROM transcriptions") != 0 {
		t.Fatal("partial shutdown transaction visible")
	}
	mustOK(t, s.recover())
	mustOK(t, s.recover())
	if count(t, s, "SELECT count(*) FROM recording_commits") != 1 || count(t, s, "SELECT count(*) FROM transcriptions WHERE raw_text='' AND file_size=64044") != 1 {
		t.Fatal("recovery lost or duplicated WAV")
	}
	t.Log("volume_full=true shutdown_write_failed=true initial_rows=0 same_wav_recovered_once=true")
}
