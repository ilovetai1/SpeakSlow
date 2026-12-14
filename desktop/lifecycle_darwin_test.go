package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDrainPersistsReaderTailOnce(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	mic := newPCM(ctx, cancel)
	first := bytes.Repeat([]byte{1, 2}, 3200)
	next := bytes.Repeat([]byte{3, 4}, 1600)
	mic.push(first)
	mic.push(next)
	var saved bytes.Buffer
	packet := make([]byte, 3200)
	n, e := mic.Read(packet)
	mustOK(t, e)
	saved.Write(packet[:n])
	cancel(errShutdown)
	mic.push([]byte{5, 6}) // callback arriving after the cutoff
	mustOK(t, mic.drain(func(b []byte) error { _, e := saved.Write(b); return e }))
	if !bytes.Equal(saved.Bytes(), append(first, next...)) {
		t.Fatal("missing, duplicate or late shutdown frames")
	}
}

func TestLiveJobQuitAndCancel(t *testing.T) {
	resources := os.Getenv("SPEAKSLOW_TEST_APP_RESOURCES")
	if resources == "" {
		t.Skip("requires real Apple Speech helper and installed assets")
	}
	for _, reason := range []error{errDiscard, errShutdown, errors.New("microphone_interrupted")} {
		t.Run(reason.Error(), func(t *testing.T) {
			s := testStore(t)
			o, e := s.options()
			mustOK(t, e)
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			mic := newPCM(ctx, cancel)
			j := &liveJob{id: uid(), gen: 17, ctx: ctx, cancel: cancel, pcm: mic}
			installLiveTestJob(t, j)
			if goActive(17) != 1 || goDelivery(17) != 1 || goDelivery(16) != 0 {
				t.Fatal("incorrect starting generation")
			}
			// An entire bounded backlog is accepted before the consumer can read.
			chunk := bytes.Repeat([]byte{0x34, 0x12}, 1600)
			expected := bytes.Repeat(chunk, 19)
			outputCalls := 0
			o.baseline = func(string) string { outputCalls++; return "" }
			ready := func() {
				for i := 0; i < 19; i++ {
					mic.push(chunk)
				}
				if reason == errDiscard {
					ui.Lock()
					j.discard(s)
					ui.Unlock()
				} else {
					cancel(reason)
				}
			}
			r, e := s.run(ctx, resources, j.id, o, ready, mic)
			if !errors.Is(e, context.Canceled) || r.fresh || outputCalls != 0 || goActive(17) != 0 || goDelivery(17) != 0 {
				t.Fatal("ended job remained deliverable")
			}
			if count(t, s, "SELECT count(*) FROM transcriptions") != 0 {
				t.Fatal("committed interrupted work")
			}
			path := filepath.Join(s.root, "audio", j.id+".wav")
			if reason != errDiscard {
				file, e := os.Open(path)
				mustOK(t, e)
				defer file.Close()
				reader, e := wavPCM(file)
				mustOK(t, e)
				payload, e := io.ReadAll(reader)
				mustOK(t, e)
				if !bytes.Equal(payload, expected) {
					t.Fatal("accepted mic backlog was not sealed")
				}
			} else if _, e = os.Stat(path); !errors.Is(e, os.ErrNotExist) {
				t.Fatal("cancelled audio survived")
			}
			mustOK(t, s.recover())
			mustOK(t, s.recover())
			want := 0
			if reason != errDiscard {
				want = 1
			}
			if count(t, s, "SELECT count(*) FROM recording_commits") != want {
				t.Fatal("wrong recovery receipts")
			}
		})
	}
}

// These tests run sequentially, with no native event loop or capture session.
func installLiveTestJob(t *testing.T, j *liveJob) {
	t.Helper()
	ui.Lock()
	if ui.job != nil || ui.quitting {
		ui.Unlock()
		t.Fatal("UI already busy")
	}
	ui.job = j
	ui.Unlock()
	t.Cleanup(func() { ui.Lock(); ui.job = nil; ui.Unlock() })
}

func TestCancelBetweenCommitAndDelivery(t *testing.T) {
	resources, wav := os.Getenv("SPEAKSLOW_TEST_APP_RESOURCES"), os.Getenv("SPEAKSLOW_TEST_SYNTH_WAV")
	if resources == "" || wav == "" {
		t.Skip("requires real native helper and fixed synthetic audio")
	}
	s := testStore(t)
	mustOK(t, s.set("enable_ai_optimization", true))
	o, e := s.options()
	mustOK(t, e)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	j := &liveJob{id: uid(), gen: 27, ctx: ctx, cancel: cancel}
	installLiveTestJob(t, j)
	f, e := os.Open(wav)
	mustOK(t, e)
	defer f.Close()
	r, e := wavPCM(f)
	mustOK(t, e)
	attempted := 0
	o.baseline = func(string) string {
		attempted++
		if count(t, s, "SELECT count(*) FROM recording_commits") != 1 {
			t.Fatal("history not yet committed")
		}
		ui.Lock()
		j.discard(s)
		ui.Unlock()
		if goDelivery(27) != 0 {
			t.Fatal("cancelled baseline passed native delivery gate")
		}
		return "已取消輸入"
	}
	_, e = s.run(ctx, resources, j.id, o, func() {}, r)
	if !errors.Is(e, context.Canceled) || attempted != 1 {
		t.Fatal("wrong post-commit cancellation boundary")
	}
	mustOK(t, s.recover())
	if count(t, s, "SELECT count(*) FROM transcriptions WHERE raw_text<>'' AND audio_path IS NOT NULL") != 1 {
		t.Fatal("committed history lost")
	}
	if _, e = os.Stat(filepath.Join(s.root, "audio", j.id+".wav")); e != nil {
		t.Fatal("committed audio lost")
	}
}

func TestDiscardPersistenceFailureSuppressesDelivery(t *testing.T) {
	s := testStore(t)
	_, e := s.Exec("CREATE TRIGGER deny_discard BEFORE INSERT ON recording_discards BEGIN SELECT RAISE(ABORT,'fixture'); END")
	mustOK(t, e)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	j := &liveJob{id: uid(), gen: 37, ctx: ctx, cancel: cancel}
	installLiveTestJob(t, j)
	ui.Lock()
	j.discard(s)
	ui.Unlock()
	if goDelivery(37) != 0 || !errors.Is(context.Cause(ctx), errDiscard) || !j.discardMarkerFailed {
		t.Fatal("failed discard must suppress output and surface persistence error")
	}
	if j.discardStatus(errDiscardCleanup) == j.discardStatus(nil) {
		t.Fatal("cleanup error concealed")
	}
}

func TestPacedMicStreamStopsAndCommits(t *testing.T) {
	resources, input := os.Getenv("SPEAKSLOW_TEST_APP_RESOURCES"), os.Getenv("SPEAKSLOW_TEST_SYNTH_WAV")
	if resources == "" || input == "" {
		t.Skip("requires Apple Speech helper and generated PCM16 speech")
	}
	f, e := os.Open(input)
	mustOK(t, e)
	defer f.Close()
	reader, e := wavPCM(f)
	mustOK(t, e)
	s := testStore(t)
	o, e := s.options()
	mustOK(t, e)
	deadline, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	ctx, cancel := context.WithCancelCause(deadline)
	defer cancel(nil)
	mic := newPCM(ctx, cancel)
	type capture struct {
		bytes   int64
		stopped time.Time
	}
	ended := make(chan capture, 1)
	ready := func() {
		go func() {
			ticker := time.NewTicker(100 * time.Millisecond)
			defer ticker.Stop()
			packet := make([]byte, 3200)
			var sent int64
			defer func() { ended <- capture{sent, time.Now()}; mic.close() }()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
				n, e := io.ReadFull(reader, packet)
				if n > 0 {
					mic.push(packet[:n])
					sent += int64(n)
				}
				if e == io.EOF || e == io.ErrUnexpectedEOF {
					return
				}
				if e != nil {
					cancel(e)
					return
				}
			}
		}()
	}
	id := uid()
	r, e := s.run(ctx, resources, id, o, ready, mic)
	finished := time.Now()
	mustOK(t, e)
	captured := <-ended
	if !r.fresh || r.bytes != captured.bytes || r.text == "" {
		t.Fatal("incomplete paced recording result")
	}
	var file string
	var stored int64
	mustOK(t, s.QueryRow("SELECT audio_path,file_size FROM transcriptions JOIN recording_commits ON id=transcription_id WHERE job_id=?", id).Scan(&file, &stored))
	if stored != captured.bytes+44 {
		t.Fatal("truncated final packet")
	}
	saved, e := os.ReadFile(file)
	mustOK(t, e)
	_, e = f.Seek(0, io.SeekStart)
	mustOK(t, e)
	original, e := wavPCM(f)
	mustOK(t, e)
	inputBytes, e := io.ReadAll(original)
	mustOK(t, e)
	if !bytes.Equal(saved[:44], header(captured.bytes)) || !bytes.Equal(saved[44:], inputBytes) {
		t.Fatal("captured PCM differs from source")
	}
	mustOK(t, s.recover())
	if count(t, s, "SELECT count(*) FROM transcriptions") != 1 {
		t.Fatal("duplicate recording")
	}
	t.Logf("paced_pcm_bytes=%d stop_to_job_return_ms=%d history_rows=1", r.bytes, finished.Sub(captured.stopped).Milliseconds())
}
