package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestFileQueueRetainsEveryOutcomeUntilNewBatch(t *testing.T) {
	var q fileQueue
	q.add([]string{"/one/a.wav", "/two/b.wav"})
	if q.start() != "/one/a.wav" || q.rows[0].path != "" || q.rows[1].state != "等候中" {
		t.Fatal("first job did not release its queued path")
	}
	q.add([]string{"/three/a.wav"})
	q.finish(false, "已取消")
	if q.start() != "/two/b.wav" {
		t.Fatal("changed accepted order")
	}
	q.finish(true, "已存入歷史")
	if q.start() != "/three/a.wav" || q.finish(false, "WAV 檔案不完整") != "WAV 檔案不完整 · 已存 1/3" {
		t.Fatal("incorrect batch totals")
	}
	q.add(nil)
	if q.rows[0].state != "已取消" || q.rows[1].state != "已存入歷史" || q.rows[2].name != "a.wav" {
		t.Fatal("lost an earlier outcome")
	}
	q.add([]string{"/another/c.wav"})
	if len(q.rows) != 1 || q.done != 0 || q.saved != 0 || q.start() != "/another/c.wav" {
		t.Fatal("new batch inherited prior results")
	}
}

func TestWAVReadAfterSourceShrinks(t *testing.T) {
	for _, cut := range []int64{3200, 3201} {
		path := filepath.Join(t.TempDir(), "synthetic.wav")
		mustOK(t, os.WriteFile(path, append(header(6400), make([]byte, 6400)...), 0600))
		f, err := os.Open(path)
		mustOK(t, err)
		defer f.Close()
		r, err := wavPCM(f)
		mustOK(t, err)
		mustOK(t, os.Truncate(path, 44+cut))
		n, err := io.Copy(io.Discard, r)
		if n != 3200 || !errors.Is(err, errTruncatedWAV) {
			t.Fatal("early EOF accepted as complete audio")
		}
	}
}
