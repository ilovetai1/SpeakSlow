package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestDefaultAppleDictationAndExplicitOverrides(t *testing.T) {
	s := testStore(t)
	for _, profile := range []string{"", "accurate", "responsive", "dictation"} {
		want := profile
		if profile == "" {
			want = "dictation"
		} else {
			mustOK(t, s.set("apple_response_profile", profile))
		}
		o, err := s.options()
		mustOK(t, err)
		if o.profile != want || o.polish || !o.paste || o.enter {
			t.Fatalf("profile=%q, want %q, polish=%v paste=%v enter=%v", o.profile, want, o.polish, o.paste, o.enter)
		}
	}
}

// Drive the production live PCM queue at 16 kHz. No microphone or global
// input event participates. Keep the stream open until we check the database.
func TestLiveSyntheticApplePreviewBeforeStop(t *testing.T) {
	res, input := os.Getenv("SPEAKSLOW_TEST_APP_RESOURCES"), os.Getenv("SPEAKSLOW_TEST_SYNTH_WAV")
	if res == "" || input == "" {
		t.Skip("requires Apple Speech and a generated WAV")
	}
	for _, profile := range []string{"accurate", "responsive", "dictation"} {
		t.Run(profile, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			engine, err := launchApple(ctx, filepath.Join(res, "apple-speech"), uid(), profile)
			mustOK(t, err)
			probe, err := engine.call("probe", nil)
			engine.close()
			mustOK(t, err)
			switch probe.Result.State {
			case "ready":
				testPacedPreview(t, res, input, profile)
			case "needs_download", "downloading", "unavailable":
				t.Skipf("profile=%s asset_state=%s", profile, probe.Result.State)
			default:
				t.Fatal("unexpected asset probe state")
			}
		})
	}
}

func testPacedPreview(t *testing.T, res, input, profile string) {
	t.Helper()
	s := testStore(t)
	var polished atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		polished.Add(1)
		io.WriteString(w, `{"choices":[{"message":{"content":"合成定稿"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	mustOK(t, s.configureProvider("custom", server.URL, "fixture", "fixture", "wait_for_polished"))
	mustOK(t, s.set("enable_ai_optimization", true))
	mustOK(t, s.set("enable_streaming_mode", true))
	mustOK(t, s.set("apple_response_profile", profile))
	o, err := s.options()
	mustOK(t, err)
	if o.profile != profile {
		t.Fatal("saved Apple profile lost")
	}
	f, err := os.Open(input)
	mustOK(t, err)
	defer f.Close()
	raw, err := wavPCM(f)
	mustOK(t, err)
	ctx, cancel := context.WithCancelCause(context.Background())
	mic := newPCM(ctx, cancel)
	ready := make(chan struct{})
	observed := make(chan time.Time, 1)
	var previews, baselineCalls int
	o.preview = func(text string) {
		if text != "" {
			previews++
			select {
			case observed <- time.Now():
			default:
			}
		}
	}
	o.baseline = func(string) string { baselineCalls++; return "" }
	done := make(chan struct{})
	var final result
	var terminal error
	go func() { defer close(done); final, terminal = s.run(ctx, res, uid(), o, func() { close(ready) }, mic) }()
	defer func() { cancel(nil); mic.close(); <-done }()
	select {
	case <-ready:
	case <-done:
		t.Fatalf("speech preparation: %s", safeCode(terminal))
	case <-time.After(30 * time.Second):
		t.Fatal("speech preparation timed out")
	}
	start := time.Now()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	heard := false
	var elapsed time.Duration
	frames := 0
	for {
		select {
		case <-done:
			t.Fatalf("session ended before stop: %s", safeCode(terminal))
		case <-tick.C:
			b := make([]byte, 3200)
			n, readErr := io.ReadFull(raw, b)
			if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
				t.Fatal("synthetic input read failed")
			}
			mic.push(b)
			frames += len(b) / 2
			if !heard {
				select {
				case at := <-observed:
					heard = true
					elapsed = at.Sub(start)
				default:
				}
			}
			if heard && n == 0 {
				if polished.Load() != 0 || count(t, s, "SELECT count(*) FROM transcriptions")+count(t, s, "SELECT count(*) FROM recording_commits") != 0 {
					t.Fatal("preview persisted before stop")
				}
				mic.close()
				<-done
				mustOK(t, terminal)
				if !final.fresh || final.text != "合成定稿" || polished.Load() != 1 || baselineCalls != 0 || count(t, s, "SELECT count(*) FROM transcriptions JOIN recording_commits ON id=transcription_id") != 1 {
					t.Fatal("unexpected output or receipt")
				}
				t.Logf("profile=%s synthetic=true capture_start_to_first_preview_ms=%d generated_frames=%d preview_updates=%d model_requests_before_stop=0 model_requests_after_stop=1 receipts=1", profile, elapsed.Milliseconds(), frames, previews)
				return
			}
			if time.Since(start) > 20*time.Second {
				t.Fatal("no preview during synthetic live input")
			}
		}
	}
}

func TestPreviewBelongsToCurrentResultGeneration(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	j := &liveJob{gen: 23, ctx: ctx, pcm: newPCM(ctx, cancel)}
	next := &liveJob{gen: 24, ctx: ctx}
	ui.Lock()
	oldJob, oldGen, oldResult, oldPreview, oldPending := ui.job, ui.resultGeneration, ui.resultText, ui.previewText, ui.resultRefreshPending
	ui.job, ui.resultGeneration, ui.resultText, ui.previewText, ui.resultRefreshPending = j, j.gen, "", "", true
	ui.Unlock()
	t.Cleanup(func() {
		ui.Lock()
		defer ui.Unlock()
		ui.job, ui.resultGeneration, ui.resultText, ui.previewText, ui.resultRefreshPending = oldJob, oldGen, oldResult, oldPreview, oldPending
	})
	check := func(preview, result string) {
		t.Helper()
		ui.Lock()
		defer ui.Unlock()
		if ui.previewText != preview || ui.resultText != result {
			t.Fatal("provisional or copyable result has wrong owner")
		}
	}
	j.preview("初步")
	check("初步", "")
	ui.Lock()
	j.stopping = true
	clearPreviewLocked()
	ui.Unlock()
	j.preview("延遲")
	check("", "")
	ui.Lock()
	ui.job = next
	ui.resultGeneration = next.gen
	ui.Unlock()
	next.preview("新預覽")
	j.preview("")
	j.present("舊定稿")
	check("新預覽", "")
	next.present("新定稿")
	next.preview("晚到預覽")
	check("", "新定稿")
}
