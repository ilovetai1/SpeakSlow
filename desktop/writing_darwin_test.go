package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"unicode"
)

func TestScopedWordsInAppleSpeechJob(t *testing.T) {
	resources, input := os.Getenv("SPEAKSLOW_TEST_APP_RESOURCES"), os.Getenv("SPEAKSLOW_TEST_SYNTH_WAV")
	if resources == "" || input == "" {
		t.Skip("requires Apple Speech and a generated fixture")
	}
	ctx := context.Background()
	s := testStore(t)
	mustOK(t, s.set("convert_transcription", false))
	base, e := s.transcribeFile(ctx, resources, uid(), input, nil)
	mustOK(t, e)
	var term string
	// Derive the rule from the actual synthetic recognizer output. Never print it.
	run := []rune{}
	for _, r := range base.text {
		if !unicode.IsLetter(r) {
			run = run[:0]
			continue
		}
		run = append(run, r)
		if len(run) == 2 {
			term = string(run)
			break
		}
	}
	if term == "" {
		t.Fatal("fixture has no eligible term")
	}
	const app = "org.fixture.target"
	const replacement = "合成專詞"
	mustOK(t, s.set("scoped_dictionary_rules_v1", map[string]any{"version": 1, "rules": []map[string]any{fixtureRule("rule", app, term, replacement, true)}}))
	o, e := s.options()
	mustOK(t, e)
	var calls int
	o.stoppedBundle = func() string { calls++; return app }
	f, e := os.Open(input)
	mustOK(t, e)
	defer f.Close()
	reader, e := wavPCM(f)
	mustOK(t, e)
	id := uid()
	r, e := s.run(ctx, resources, id, o, func() {}, reader)
	mustOK(t, e)
	if calls != 1 || !r.fresh || !strings.Contains(r.text, replacement) {
		t.Fatal("scope did not reach finalization")
	}
	var raw, final string
	mustOK(t, s.QueryRow("SELECT raw_text,text FROM transcriptions JOIN recording_commits ON id=transcription_id WHERE job_id=?", id).Scan(&raw, &final))
	if !strings.Contains(raw, term) || strings.Contains(raw, replacement) || final != r.text {
		t.Fatal("wrong original or final text")
	}
	again, e := s.transcribeFile(ctx, resources, uid(), input, nil)
	mustOK(t, e)
	if strings.Contains(again.text, replacement) || !strings.Contains(again.text, term) {
		t.Fatal("file used an App-specific rule")
	}
}
