package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Opt-in: synthesize the fixed public sample yourself; never search a user profile
// for audio. Sherpa can be exercised on the Mac as a protocol check only.
func TestSherpaNativeProtocol(t *testing.T) {
	resources := os.Getenv("SPEAKSLOW_TEST_SHERPA_DIR")
	wav := os.Getenv("SPEAKSLOW_TEST_SYNTH_WAV")
	if resources == "" || wav == "" {
		t.Skip("requires isolated runtime and synthetic WAV")
	}
	s := testStore(t)
	dir := filepath.Join(s.root, "audio")
	mustOK(t, os.Mkdir(dir, 0700))
	b, e := os.ReadFile(wav)
	mustOK(t, e)
	path := filepath.Join(dir, "synthetic.wav")
	mustOK(t, os.WriteFile(path, b, 0600))
	r, e := recognizeSherpa(context.Background(), resources, path)
	mustOK(t, e)
	if r.text == "" || r.raw == "" {
		t.Fatal("Sherpa omitted recognition text")
	}
	t.Logf("sherpa_raw_chars=%d final_chars=%d", len([]rune(r.raw)), len([]rune(r.text)))
}
func TestAppleHelperDeathAndRetry(t *testing.T) {
	resources := os.Getenv("SPEAKSLOW_TEST_APP_RESOURCES")
	if resources == "" {
		t.Skip("requires macOS 27 arm64 and installed zh-TW assets")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	path := filepath.Join(resources, "apple-speech")
	a, e := startApple(ctx, path, uid(), "accurate")
	mustOK(t, e)
	mustOK(t, a.cmd.Process.Kill())
	if e = a.feed(make([]byte, 3200)); e == nil {
		t.Fatal("dead helper acknowledged audio")
	}
	a.close()
	next, e := startApple(ctx, path, uid(), "accurate")
	mustOK(t, e)
	next.close()
}

func TestAppleRecoveryRerecognition(t *testing.T) {
	resources := os.Getenv("SPEAKSLOW_TEST_APP_RESOURCES")
	input := os.Getenv("SPEAKSLOW_TEST_SYNTH_WAV")
	if resources == "" || input == "" {
		t.Skip("requires native helper and fixed synthetic fixture")
	}
	f, e := os.Open(input)
	mustOK(t, e)
	defer f.Close()
	r, e := wavPCM(f)
	mustOK(t, e)
	s := testStore(t)
	p, e := newSpool(s.root, uid())
	mustOK(t, e)
	b := make([]byte, 3200)
	for {
		n, e := r.Read(b)
		if n > 0 {
			mustOK(t, p.append(b[:n]))
		}
		if e == io.EOF {
			break
		}
		mustOK(t, e)
	}
	mustOK(t, p.close())
	mustOK(t, s.recover())
	id, e := s.lastInterrupted()
	mustOK(t, e)
	mustOK(t, s.retry(context.Background(), resources, id))
	mustOK(t, s.recover())
	if count(t, s, "SELECT COUNT(*) FROM transcriptions WHERE length(raw_text)>0") != 1 || count(t, s, "SELECT COUNT(*) FROM recording_commits") != 1 {
		t.Fatal("retry lost history ownership")
	}
}

func TestAppleLocalPolishPolicy(t *testing.T) {
	resources := os.Getenv("SPEAKSLOW_TEST_APP_RESOURCES")
	wav := os.Getenv("SPEAKSLOW_TEST_SYNTH_WAV")
	if resources == "" || wav == "" {
		t.Skip("requires isolated Apple model runtime and fixed synthetic fixture")
	}
	s := testStore(t)
	mustOK(t, s.set("enable_ai_optimization", true))
	for _, mode := range []string{"fast", "wait_for_polished"} {
		style := "message"
		if mode == "wait_for_polished" {
			style = "email"
		}
		mustOK(t, s.set("writing_profile", style))
		mustOK(t, s.set("apple_polishing_output_mode", mode))
		o, e := s.options()
		mustOK(t, e)
		id := uid()
		outputs := 0
		var presented []string
		o.present = func(text string) { presented = append(presented, text) }
		o.baseline = func(text string) string {
			outputs++
			if count(t, s, "SELECT count(*) FROM recording_commits WHERE job_id='"+id+"'") != 1 {
				t.Fatal("baseline delivered before commit")
			}
			return ""
		}
		f, e := os.Open(wav)
		mustOK(t, e)
		r, e := wavPCM(f)
		mustOK(t, e)
		res, e := s.run(context.Background(), resources, id, o, func() {}, r)
		mustOK(t, e)
		mustOK(t, f.Close())
		if mode == "fast" && (outputs != 1 || !res.baselineHandled) || mode != "fast" && (outputs != 0 || res.baselineHandled) {
			t.Fatal("incorrect baseline delivery")
		}
		var raw, final string
		mustOK(t, s.QueryRow("SELECT raw_text,text FROM transcriptions JOIN recording_commits ON id=transcription_id WHERE job_id=?", id).Scan(&raw, &final))
		if len(presented) == 0 || presented[0] == "" || presented[len(presented)-1] != final {
			t.Fatal("panel did not expose the initial recognition and saved final text")
		}
		if raw == "" || final == "" {
			t.Fatal("missing raw or final text")
		}
		if res.issue != "" && raw != final {
			t.Fatal("raw lost on polishing failure")
		}
		t.Logf("mode=%s writing_profile=%s native_polish_completed=%t raw_chars=%d final_chars=%d baseline_deliveries=%d", mode, style, res.issue == "", len([]rune(raw)), len([]rune(final)), outputs)
	}
}

func TestRejectedFastPasteKeepsOneReceiptAndSpecificIssue(t *testing.T) {
	resources, wav := os.Getenv("SPEAKSLOW_TEST_APP_RESOURCES"), os.Getenv("SPEAKSLOW_TEST_SYNTH_WAV")
	if resources == "" || wav == "" {
		t.Skip("requires packaged Apple helpers and synthesized speech")
	}
	s := testStore(t)
	mustOK(t, s.set("enable_ai_optimization", true))
	mustOK(t, s.set("apple_polishing_output_mode", "fast"))
	o, e := s.options()
	mustOK(t, e)
	const rejection = "焦點已變更，文字已保存在歷史"
	attempts := 0
	o.baseline = func(string) string { attempts++; return rejection }
	f, e := os.Open(wav)
	mustOK(t, e)
	defer f.Close()
	pcm, e := wavPCM(f)
	mustOK(t, e)
	result, e := s.run(context.Background(), resources, uid(), o, func() {}, pcm)
	mustOK(t, e)
	if attempts != 1 || !result.baselineHandled || !strings.Contains(result.issue, rejection) {
		t.Fatal("lost rejection reason or issued another output")
	}
	if count(t, s, "SELECT count(*) FROM transcriptions JOIN recording_commits ON id=transcription_id WHERE raw_text<>''") != 1 {
		t.Fatal("delivery rejection changed the receipt")
	}
}

func TestAppleFastPolishDoesNotOverwriteRevisedHistory(t *testing.T) {
	resources, wav := os.Getenv("SPEAKSLOW_TEST_APP_RESOURCES"), os.Getenv("SPEAKSLOW_TEST_SYNTH_WAV")
	if resources == "" || wav == "" {
		t.Skip("requires packaged Apple model runtime and synthetic speech")
	}
	s := testStore(t)
	mustOK(t, s.set("enable_ai_optimization", true))
	mustOK(t, s.set("apple_polishing_output_mode", "fast"))
	for _, update := range []string{"processed_text='fixture edit'", "updated_at='2000-01-01 00:00:00'"} {
		o, err := s.options()
		mustOK(t, err)
		id := uid()
		presented := 0
		o.present = func(string) { presented++ }
		o.baseline = func(text string) string {
			_, err := s.Exec("UPDATE transcriptions SET "+update+" WHERE id=(SELECT transcription_id FROM recording_commits WHERE job_id=?)", id)
			mustOK(t, err)
			return ""
		}
		f, err := os.Open(wav)
		mustOK(t, err)
		r, err := wavPCM(f)
		mustOK(t, err)
		got, err := s.run(context.Background(), resources, id, o, func() {}, r)
		mustOK(t, err)
		mustOK(t, f.Close())
		var saved string
		mustOK(t, s.QueryRow("SELECT text FROM transcriptions WHERE id=(SELECT transcription_id FROM recording_commits WHERE job_id=?)", id).Scan(&saved))
		if !got.fresh || saved != got.text || presented != 1 || !strings.Contains(got.issue, "未套用延後潤稿") {
			t.Fatal("late model result replaced a newer history revision")
		}
	}
	if count(t, s, "SELECT count(*) FROM recording_commits") != 2 {
		t.Fatal("unexpected retry receipt")
	}
}
