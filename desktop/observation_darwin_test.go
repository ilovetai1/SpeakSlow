package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

func TestCorrectionWordUsesMacLexicalBoundaries(t *testing.T) {
	for _, tc := range []struct{ before, after, from, to string }{
		{"請洽 台灣公司。", "請洽 臺灣公司。", "台灣", "臺灣"},
		{"使用 SpeekSlow。", "使用 SpeakSlow。", "SpeekSlow", "SpeakSlow"},
		{"🍊 使用 SpeekSlow。", "🍊 使用 SpeakSlow。", "SpeekSlow", "SpeakSlow"},
		{"日期10月", "日期11月", "", ""}, {"錯字\n下一行", "正字\n下一行", "", ""},
		{"北京和上海", "南京和台北", "", ""}, {"這是一大段原文", "完全不同的另一段內容", "", ""},
		{"日期１月", "日期２月", "", ""},
	} {
		r, ok := changedWord(tc.before, tc.after, macWordSpans)
		if ok != (tc.from != "") || r.Original != tc.from || r.Replacement != tc.to {
			t.Errorf("lexical pair mismatch for case %q", tc.from)
		}
	}
}

type syntheticField struct {
	Text                            string
	SelectionStart, SelectionLength int
	available                       bool
	positions, reads, maxRead       int
}

func (f *syntheticField) position() (fieldPosition, bool) {
	f.positions++
	return fieldPosition{utf16Length(f.Text), f.SelectionStart, f.SelectionLength}, f.available
}
func (f *syntheticField) text(start, length int) (string, bool) {
	f.reads++
	f.maxRead = max(f.maxRead, length)
	r := utf16.Encode([]rune(f.Text))
	if !f.available || start < 0 || length < 0 || start+length > len(r) {
		return "", false
	}
	return string(utf16.Decode(r[start : start+length])), true
}
func TestCorrectionObservationBoundaries(t *testing.T) {
	s := testStore(t)
	const bundle = "com.fixture.editor"
	const expected = "使用 SpeekSlow。"
	prefix := strings.Repeat("前", 60)
	suffix := strings.Repeat("後", 60)
	field := &syntheticField{Text: prefix + "舊文" + suffix, SelectionStart: 60, SelectionLength: 2, available: true}
	m := &correctionMonitor{}
	if m.prepare(s, bundle, expected, field) || field.positions != 0 || field.reads != 0 {
		t.Fatal("read field without opt-in")
	}
	mustOK(t, s.saveObservationSettings(true, []string{bundle}))
	if m.prepare(s, bundle, expected, field) || field.positions != 0 {
		t.Fatal("read excluded app")
	}
	mustOK(t, s.saveObservationSettings(true, []string{}))
	if m.prepare(s, "com.speakslow.v3.candidate", expected, field) || field.positions != 0 {
		t.Fatal("read candidate's own fields")
	}
	valid := func() bool { return true }
	prepare := func() {
		field.Text = prefix + "舊文" + suffix
		field.SelectionStart, field.SelectionLength, field.available = 60, 2, true
		if !m.prepare(s, bundle, expected, field) {
			t.Fatal("eligible prepare rejected")
		}
		field.Text = prefix + expected + suffix
		field.SelectionStart, field.SelectionLength = 60+utf16Length(expected), 0
	}
	prove := func() {
		prepare()
		if !m.poll(s, field, time.Now, macWordSpans, valid) {
			t.Fatal("insertion not proven")
		}
	}
	prepare()
	field.SelectionStart--
	if m.poll(s, field, time.Now, macWordSpans, valid) || m.status != "unproven" {
		t.Fatal("accepted wrong caret")
	}
	prepare()
	field.Text = strings.Replace(field.Text, "Speek", "Speak", 1)
	if m.poll(s, field, time.Now, macWordSpans, valid) {
		t.Fatal("first read did not prove exact insertion")
	}
	prove()
	r := field.positions
	if m.poll(s, field, func() time.Time { return m.watch.deadline }, macWordSpans, valid) || r != field.positions {
		t.Fatal("read beyond deadline")
	}
	prove()
	field.available = false
	if m.poll(s, field, time.Now, macWordSpans, valid) {
		t.Fatal("continued after target loss")
	}
	prove()
	field.Text = "外" + strings.Repeat("前", 58) + "異" + expected + suffix
	if m.poll(s, field, time.Now, macWordSpans, valid) {
		t.Fatal("accepted changed anchor")
	}
	prove()
	field.SelectionStart = 1
	if m.poll(s, field, time.Now, macWordSpans, valid) {
		t.Fatal("continued outside inserted text")
	}
	prove()
	r = field.positions
	mustOK(t, s.saveObservationSettings(false, []string{}))
	if m.poll(s, field, time.Now, macWordSpans, valid) || field.positions != r {
		t.Fatal("read after switch off")
	}
	mustOK(t, s.saveObservationSettings(true, []string{}))
	prove()
	field.Text = prefix + "使用 SpeakSlow。" + suffix
	calls := 0
	if m.poll(s, field, time.Now, macWordSpans, func() bool { calls++; return calls == 1 }) || m.status != "stopped" {
		t.Fatal("accepted late edit")
	}
	if count(t, s, "SELECT count(*) FROM settings WHERE key='correction_learning_v1'") != 0 {
		t.Fatal("persisted an ineligible sample")
	}
	prove()
	field.Text = prefix + "使用 SpeakSlow。" + suffix
	deadline := m.watch.deadline
	clockCalls := 0
	if m.poll(s, field, func() time.Time {
		clockCalls++
		if clockCalls == 1 {
			return deadline.Add(-time.Millisecond)
		}
		return deadline
	}, macWordSpans, valid) || m.status != "expired" {
		t.Fatal("slow sample crossed the deadline")
	}
	prove()
	r = field.positions
	mustOK(t, s.saveObservationSettings(true, []string{bundle}))
	if m.poll(s, field, time.Now, macWordSpans, valid) || field.positions != r {
		t.Fatal("read after active target excluded")
	}
	mustOK(t, s.saveObservationSettings(true, []string{}))
	if count(t, s, "SELECT count(*) FROM settings WHERE key='correction_learning_v1'") != 0 {
		t.Fatal("expired or excluded sample persisted")
	}
	for range 2 {
		prove()
		field.Text = prefix + "使用 SpeakSlow。" + suffix
		if m.poll(s, field, time.Now, macWordSpans, valid) || m.status != "added" {
			t.Fatal("eligible edit missing")
		}
	}
	if field.maxRead > 50 {
		t.Fatal("read beyond expected sample or flank")
	}
	var q struct{ Candidates []correction }
	mustOK(t, s.setting(learningQueue, &q))
	if len(q.Candidates) != 1 || q.Candidates[0].Count != 2 || q.Candidates[0].State != "pending" || q.Candidates[0].Original != "SpeekSlow" {
		t.Fatal("pending pair did not coalesce")
	}
	var raw string
	mustOK(t, s.QueryRow("SELECT value FROM settings WHERE key=?", learningQueue).Scan(&raw))
	if strings.Contains(raw, "使用") || strings.Contains(raw, "前") || strings.Contains(raw, "後") {
		t.Fatal("persisted observation context")
	}
	if count(t, s, "SELECT count(*) FROM dictionary") != 0 {
		t.Fatal("unapproved rule entered dictionary")
	}
}

type ownedMacField struct {
	input io.Writer
	reply *json.Decoder
}

func (f ownedMacField) request(command string, v any) bool {
	_, err := fmt.Fprintln(f.input, command)
	return err == nil && f.reply.Decode(v) == nil
}
func (f ownedMacField) position() (fieldPosition, bool) {
	var p fieldPosition
	ok := f.request("position", &p)
	return p, ok
}
func (f ownedMacField) text(start, length int) (string, bool) {
	var value string
	ok := f.request(fmt.Sprintf("range %d %d", start, length), &value)
	return value, ok
}

func TestOwnedAppKitCorrectionToSnapshot(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "owned-text")
	cmd := exec.Command("xcrun", "clang", "-fobjc-arc", "-framework", "AppKit", "../scripts/mac-correction-fixture.m", "-o", bin)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile owned field fixture: %s", out)
	}
	proc := exec.Command(bin)
	input, err := proc.StdinPipe()
	mustOK(t, err)
	output, err := proc.StdoutPipe()
	mustOK(t, err)
	mustOK(t, proc.Start())
	defer func() {
		input.Close()
		if e := proc.Wait(); e != nil {
			t.Errorf("owned field failed: %v", e)
		}
	}()
	field := ownedMacField{input, json.NewDecoder(output)}
	var accepted bool
	s := testStore(t)
	mustOK(t, s.saveObservationSettings(true, []string{}))
	m := &correctionMonitor{}
	if !m.prepare(s, "com.fixture.editor", "這是語音測試。", field) || !field.request("insert", &accepted) || !accepted ||
		!m.poll(s, field, time.Now, macWordSpans, func() bool { return true }) ||
		!field.request("edit", &accepted) || !accepted || m.poll(s, field, time.Now, macWordSpans, func() bool { return true }) || m.status != "added" {
		t.Fatal("AppKit edit did not produce pending candidate")
	}
	rows, err := s.learningRows()
	mustOK(t, err)
	if len(rows) != 1 || rows[0].Original != "測試" || rows[0].Replacement != "驗證" {
		t.Fatal("wrong candidate")
	}
	if path := os.Getenv("SPEAKSLOW_TEST_LEARNING_SNAPSHOT"); path != "" {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("snapshot destination must be new")
		}
		mustOK(t, s.set("hotkey_enabled", map[string]bool{"typeless-recording": false, "copy-last": false}))
		_, err = s.Exec("VACUUM INTO ?", path)
		mustOK(t, err)
	}
}

func TestObservedCandidateAdmissionIsAtomic(t *testing.T) {
	s := testStore(t)
	const id = "com.fixture.editor"
	future := time.Now().Add(time.Minute)
	pair := wordRule{"測試", "驗證"}
	mustOK(t, s.saveObservationSettings(true, []string{id}))
	status, err := s.addObservedPair(id, pair, future)
	mustOK(t, err)
	if status != "off" {
		t.Fatal("excluded app admitted")
	}
	mustOK(t, s.saveObservationSettings(true, []string{}))
	status, err = s.addObservedPair(id, pair, time.Now().Add(-time.Second))
	mustOK(t, err)
	if status != "expired" || count(t, s, "SELECT count(*) FROM settings WHERE key='correction_learning_v1'") != 0 {
		t.Fatal("expired write visible")
	}
	cs := []map[string]any{candidateFixture("first", pair.Original, pair.Replacement, 0)}
	for i := 1; i < 100; i++ {
		c := candidateFixture(fmt.Sprintf("id-%d", i), "合成", "詞條", 0)
		c["bundleId"] = fmt.Sprintf("com.fixture.other%d", i)
		cs = append(cs, c)
	}
	seedCandidates(t, s, cs...)
	status, err = s.addObservedPair(id, wordRule{"另外", "新增"}, future)
	mustOK(t, err)
	if status != "full" {
		t.Fatal("unbounded candidate queue")
	}
	status, err = s.addObservedPair(id, pair, future)
	mustOK(t, err)
	if status != "added" {
		t.Fatal("did not coalesce an existing candidate at capacity")
	}
	var q struct{ Candidates []correction }
	mustOK(t, s.setting(learningQueue, &q))
	if len(q.Candidates) != 100 || q.Candidates[0].Count != 2 {
		t.Fatal("coalesced count incorrect")
	}
	_, err = s.Exec("CREATE TRIGGER reject_observed BEFORE UPDATE ON settings WHEN OLD.key='correction_learning_v1' BEGIN SELECT RAISE(ABORT,'fixture');END")
	mustOK(t, err)
	_, err = s.addObservedPair(id, pair, future)
	if err == nil {
		t.Fatal("write failure silently succeeded")
	}
	mustOK(t, s.setting(learningQueue, &q))
	if q.Candidates[0].Count != 2 || count(t, s, "SELECT count(*) FROM dictionary") != 0 {
		t.Fatal("partially published change")
	}
}
