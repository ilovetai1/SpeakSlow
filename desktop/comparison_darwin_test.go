package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestComparisonCERAndLimits(t *testing.T) {
	for _, v := range []struct{ ref, actual, want string }{
		{" ＡＢＣ，台灣！", "abc 台灣", "0.00%（0／5）"}, {strings.Repeat("字", 32), strings.Repeat("字", 31), "3.13%（1／32）"},
		{"甲\u0085乙", "甲乙", "33.33%（1／3）"},
		{"台灣", "臺灣", "50.00%（1／2）"},
		{"說話", "說說話了", "100.00%（2／2）"}, {"甲乙", "", "100.00%（2／2）"},
		{"， \uFEFF", "詞", "未填參考文字"}, {"🍊猫", "🍊", "50.00%（1／2）"},
		{strings.Repeat("字", 2001), "字", "每份文字的計分上限為 2000 字"},
	} {
		if comparisonScore(v.ref, v.actual) != v.want {
			t.Fatal("unexpected CER")
		}
	}
}
func TestComparisonRealStereoAndSourceIdentity(t *testing.T) {
	res, wav := os.Getenv("SPEAKSLOW_TEST_APP_RESOURCES"), os.Getenv("SPEAKSLOW_TEST_SYNTH_WAV")
	if res == "" || wav == "" {
		t.Skip("needs packaged Apple Speech and synthetic fixture")
	}
	s := testStore(t)
	dir := filepath.Join(s.root, "imported-audio")
	mustOK(t, os.Mkdir(dir, 0700))
	path := filepath.Join(dir, "synthetic.wav")
	mustOK(t, exec.Command("/usr/bin/afconvert", "-f", "WAVE", "-d", "LEI16@44100", "-c", "2", wav, path).Run())
	_, err := s.Exec("INSERT INTO transcriptions(id,text,raw_text,audio_path) VALUES(1,'舊定稿','舊原文',?)", path)
	mustOK(t, err)
	f, err := os.Open(path)
	mustOK(t, err)
	audio, err := nativeWAV(f)
	mustOK(t, err)
	n, err := io.Copy(io.Discard, audio.Reader)
	mustOK(t, err)
	mustOK(t, f.Close())
	data, err := os.ReadFile(path)
	mustOK(t, err)
	hash := sha256.Sum256(data)
	start := time.Now()
	replay, err := s.compareHistory(context.Background(), res, 1, "responsive", true, func(int, string) {})
	mustOK(t, err)
	if len(replay.Passes) != 2 || replay.SourceSHA256 != hex.EncodeToString(hash[:]) || replay.Passes[0].Profile != "dictation" || replay.Passes[1].Profile != "responsive" {
		t.Fatal("inconsistent comparison identity")
	}
	for _, p := range replay.Passes {
		if p.Issue != "" || p.Text == "" || p.Rate != 44100 || p.Channels != 2 || p.Frames != n/4 || p.PrepareMS <= 0 || p.FirstTextMS == nil || *p.FirstTextMS < 0 || p.AudioEndToFinalMS < 0 {
			t.Fatal("incomplete native stereo result", p.Profile, p.Issue)
		}
	}
	if time.Since(start) < 2*time.Duration(n/4)*time.Second/44100 {
		t.Fatal("unpaced comparison")
	}
	_, err = s.compareHistory(context.Background(), res, 1, "accurate", false, func(i int, _ string) {
		if i == 0 {
			past := time.Now().Add(-time.Hour)
			mustOK(t, os.Chtimes(path, past, past))
		}
	})
	if !errors.Is(err, errHistoryChanged) {
		t.Fatal("published a changed source")
	}
	if count(t, s, "SELECT count(*) FROM transcriptions WHERE text='舊定稿' AND raw_text='舊原文'") != 1 || count(t, s, "SELECT count(*) FROM recording_commits") != 0 {
		t.Fatal("comparison mutated history")
	}
}

func TestComparisonStampsFirstTextWhileHostIsPacing(t *testing.T) {
	input, writer := io.Pipe()
	defer input.Close()
	a := appleEngine{id: "selected", lines: bufio.NewScanner(input)}
	a.timeResults()
	defer close(a.stopReader)
	event := func(id, text string) {
		data := map[string]any{"event": "result", "sessionId": id, "start": 0, "end": .1, "finalizedThrough": 0, "text": text}
		mustOK(t, json.NewEncoder(writer).Encode(data))
	}
	event("unrelated", "其他")
	event("selected", " ")
	start := time.Now()
	event("selected", "合成")
	mustOK(t, json.NewEncoder(writer).Encode(map[string]any{"id": "ack", "success": true}))
	mustOK(t, writer.Close())
	resume := time.Now()
	_, err := a.readReply("feed", "ack")
	mustOK(t, err)
	if a.firstText.Before(start) || a.firstText.After(resume) || a.transcript() != "合成" {
		t.Fatal("first-text measurement used the next host read or wrong session")
	}
	for range a.timedLines {
	}
}
