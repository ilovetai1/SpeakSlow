package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHistorySearchAndStablePagination(t *testing.T) {
	s := testStore(t)
	tx, e := s.Begin()
	mustOK(t, e)
	for i := 1; i <= historyPageSize*2+3; i++ {
		raw, final, processed := "原文", "定稿", ""
		switch i {
		case 1:
			raw = "舊原文 Literal%_"
		case 2:
			final = ""
			processed = "早期定稿"
		case 3:
			final = strings.Repeat("字", 1000)
		}
		_, e = tx.Exec("INSERT INTO transcriptions(id,text,raw_text,processed_text) VALUES(?,?,?,?)", i, final, raw, processed)
		mustOK(t, e)
	}
	mustOK(t, tx.Commit())
	ctx := context.Background()
	page, e := s.historyPage(ctx, "", nil)
	mustOK(t, e)
	if len(page.Items) != historyPageSize || !page.More || page.Items[0].ID != 103 {
		t.Fatal("incorrect first page")
	}
	_, e = s.Exec("INSERT INTO transcriptions(text) VALUES('new')")
	mustOK(t, e)
	second, e := s.historyPage(ctx, "", &page.Items[49].historyAnchor)
	mustOK(t, e)
	third, e := s.historyPage(ctx, "", &second.Items[49].historyAnchor)
	mustOK(t, e)
	if second.Items[0].ID != 53 || !second.More || len(third.Items) != 3 || third.More || third.Items[2].ID != 1 {
		t.Fatal("unstable page boundary")
	}
	if len([]rune(third.Items[0].Preview)) != 81 {
		t.Fatal("unbounded list preview")
	}
	for _, find := range []struct {
		q  string
		id int64
	}{{"literal%_", 1}, {"早期定稿", 2}} {
		matches, e := s.historyPage(ctx, find.q, nil)
		mustOK(t, e)
		if matches.More || len(matches.Items) != 1 || matches.Items[0].ID != find.id {
			t.Fatal("search missed old record")
		}
	}
	detail, e := s.historyDetail(2)
	mustOK(t, e)
	if detail.Final != "早期定稿" || detail.Raw != "原文" || detail.HasAudio {
		t.Fatal("legacy final fallback lost")
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, e = s.historyPage(ctx, "原文", nil); !errors.Is(e, context.Canceled) {
		t.Fatal("history read ignored cancellation")
	}
}
func TestHistoryAudioIsOwnedByProfile(t *testing.T) {
	s := testStore(t)
	dir := filepath.Join(s.root, "audio")
	mustOK(t, os.Mkdir(dir, 0700))
	regular := filepath.Join(dir, "owned.wav")
	mustOK(t, os.WriteFile(regular, header(0), 0600))
	external := filepath.Join(t.TempDir(), "external.wav")
	mustOK(t, os.WriteFile(external, header(0), 0600))
	link := filepath.Join(dir, "redirect.wav")
	mustOK(t, os.Symlink(external, link))
	for i, path := range []string{regular, external, link, filepath.Join(dir, "missing.wav"), ""} {
		_, e := s.Exec("INSERT INTO transcriptions(text,audio_path) VALUES('synthetic',?)", path)
		mustOK(t, e)
		f, e := s.historyAudio(int64(i + 1))
		if i == 0 {
			mustOK(t, e)
			mustOK(t, f.Close())
		} else if e == nil {
			f.Close()
			t.Fatal("accepted invalid recording reference")
		}
	}
}
func TestRetryDoesNotOverwriteChangedLegacyCandidate(t *testing.T) {
	s := testStore(t)
	_, e := s.Exec("INSERT INTO transcriptions(text,raw_text,processed_text,audio_path) VALUES('old','raw','candidate','test.wav')")
	mustOK(t, e)
	rec, e := s.savedRecording(1)
	mustOK(t, e)
	_, e = s.Exec("UPDATE transcriptions SET processed_text='manual edit' WHERE id=1")
	mustOK(t, e)
	if e = s.replaceRecognition(context.Background(), rec, "new raw", "new final"); e == nil || e.Error() != "history_changed" {
		t.Fatal("changed candidate overwritten")
	}
	var final, processed string
	mustOK(t, s.QueryRow("SELECT text,processed_text FROM transcriptions").Scan(&final, &processed))
	if final != "old" || processed != "manual edit" {
		t.Fatal("failed retry modified row")
	}
}

func TestHistoryOrdersByOriginalDate(t *testing.T) {
	s := testStore(t)
	_, e := s.Exec("INSERT INTO transcriptions(id,text,created_at) VALUES(1,'a','2020-02-02'),(2,'b','2020-01-01'),(3,'c','2020-02-02'),(4,'d',NULL),(5,'e',NULL)")
	mustOK(t, e)
	first, e := s.historyPage(context.Background(), "", nil)
	mustOK(t, e)
	latest, e := s.latest()
	mustOK(t, e)
	if latest != "c" {
		t.Fatal("latest text and first history row disagree")
	}
	ids := []int64{3, 1, 2, 5, 4}
	for i, id := range ids {
		if first.Items[i].ID != id {
			t.Fatal("ignored original date")
		}
	}
	anchor := first.Items[1].historyAnchor
	_, e = s.Exec("DELETE FROM transcriptions WHERE id=1")
	mustOK(t, e)
	tail, e := s.historyPage(context.Background(), "", &anchor)
	mustOK(t, e)
	if len(tail.Items) != 3 || tail.Items[0].ID != 2 {
		t.Fatal("lost page when boundary row disappeared")
	}
	tail, e = s.historyPage(context.Background(), "", &tail.Items[1].historyAnchor)
	mustOK(t, e)
	if len(tail.Items) != 1 || tail.Items[0].ID != 4 {
		t.Fatal("lost null-date records")
	}
}

func TestDeclaredTruncatedWaveCannotBecomeACompletedRecording(t *testing.T) {
	s := testStore(t)
	path := filepath.Join(s.root, "truncated.wav")
	mustOK(t, os.WriteFile(path, append(header(32000), make([]byte, 16000)...), 0600))
	f, e := os.Open(path)
	mustOK(t, e)
	defer f.Close()
	if _, cleanup, e := pcmInput(context.Background(), "", f); !errors.Is(e, errTruncatedWAV) {
		if cleanup != nil {
			cleanup()
		}
		t.Fatal("truncated container accepted")
	}
}
