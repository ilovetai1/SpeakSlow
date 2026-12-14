package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func openTestConverter(t *testing.T, o *options) {
	t.Helper()
	resources := os.Getenv("SPEAKSLOW_TEST_APP_RESOURCES")
	if resources == "" {
		resources = os.Getenv("SPEAKSLOW_TEST_TEXT_RESOURCES")
	}
	if resources == "" {
		t.Skip("requires bundled converter and its resource")
	}
	mustOK(t, o.startTextConverter(context.Background(), resources))
	t.Cleanup(o.converter.close)
}

func TestTaiwanConversionPolicy(t *testing.T) {
	s := testStore(t)
	o, e := s.options()
	mustOK(t, e)
	openTestConverter(t, &o)
	input := "软件开发、头发、发票、账户和后台。\x00 '); throw new Error(); // Apple"
	expected := "軟件開發、頭髮、發票、賬戶和後臺。\x00 '); throw new Error(); // Apple"
	for _, c := range []struct {
		name       string
		enabled    bool
		lang, want string
	}{
		{"taiwan", true, "zh-TW", expected}, {"disabled", false, "zh-TW", input}, {"english", true, "en", input}, {"simplified", true, "zh-CN", input},
	} {
		t.Run(c.name, func(t *testing.T) {
			o.convertTraditional = c.enabled
			o.language = c.lang
			got, e := o.convertOutput(input)
			mustOK(t, e)
			if got != c.want {
				t.Fatal("conversion differs from configured mode")
			}
		})
	}
}
func TestVoiceEmojisAndDictionaryOrder(t *testing.T) {
	s := testStore(t)
	resources := "../src/helpers"
	b, e := os.ReadFile(filepath.Join(resources, "builtinEmojis.json"))
	mustOK(t, e)
	var builtin map[string]string
	mustOK(t, json.Unmarshal(b, &builtin))
	keys := make([]string, 0, len(builtin))
	for k := range builtin {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var inputs, expected []string
	for _, k := range keys {
		inputs = append(inputs, k+"的表情符號")
		expected = append(expected, builtin[k])
	}
	text, e := s.voiceEmoji(resources, strings.Join(inputs, "|"))
	mustOK(t, e)
	if text != strings.Join(expected, "|") {
		t.Fatal("built-in emoji alias mismatch")
	}
	mustOK(t, s.set("custom_emojis", map[string]string{"微笑": "✨", "C++": "⭐", "a.b": "$1"}))
	sample := "微笑。的錶情，C++EMOJI、a.b符號　企鵝散步"
	got, e := s.voiceEmoji(resources, sample)
	mustOK(t, e)
	if got != "✨⭐$1企鵝散步" {
		t.Fatal("custom or literal replacement mismatch")
	}
	o, e := s.options()
	mustOK(t, e)
	openTestConverter(t, &o)
	mustOK(t, s.putEntry(dictionaryEntry{Original: "後臺", Replacement: "管理台", Enabled: true}))
	for _, c := range []struct {
		file bool
		want string
	}{{false, "✨賬戶管理台"}, {true, "✨帳戶管理台"}} {
		o.fileInput = c.file
		got, e = s.finalizeASR(resources, "微笑表情，账户后台", o)
		mustOK(t, e)
		if got != c.want {
			t.Fatal("unexpected normalization order")
		}
	}
}

func TestEditEmojiRenameRollbackAndRestoreBuiltin(t *testing.T) {
	s := testStore(t)
	mustOK(t, s.editEmoji("", " 微笑 ", "✨", false))
	mustOK(t, s.editEmoji("", "月亮", "🌙", false))
	if err := s.editEmoji("微笑", "月亮", "☆", false); err == nil {
		t.Fatal("overwrote another alias")
	}
	result, e := s.voiceEmoji("../src/helpers", "微笑表情")
	mustOK(t, e)
	if result != "✨" {
		t.Fatal("lost alias on rename conflict")
	}
	mustOK(t, s.editEmoji("微笑", "星光", "✨", false))
	result, e = s.voiceEmoji("../src/helpers", "微笑表情。星光表情")
	mustOK(t, e)
	if result != "🙂✨" {
		t.Fatal("rename did not restore builtin")
	}
	mustOK(t, s.editEmoji("星光", "", "", true))
	result, e = s.voiceEmoji("../src/helpers", "星光符號")
	mustOK(t, e)
	if result != "星光符號" {
		t.Fatal("removed alias still applied")
	}
}

func TestConverterFailureKeepsRecoverableAudio(t *testing.T) {
	resources := os.Getenv("SPEAKSLOW_TEST_APP_RESOURCES")
	input := os.Getenv("SPEAKSLOW_TEST_SYNTH_WAV")
	if resources == "" || input == "" {
		t.Skip("requires bundled helper and synthesized WAV")
	}
	// Keep a real recognizer and converter in the test bundle, but omit the
	// converter's signed dictionary. Its startup failure must preserve the spool.
	broken := t.TempDir()
	for _, name := range []string{"apple-speech", "text-convert", "builtinEmojis.json"} {
		b, e := os.ReadFile(filepath.Join(resources, name))
		mustOK(t, e)
		mustOK(t, os.WriteFile(filepath.Join(broken, name), b, 0700))
	}
	s := testStore(t)
	ctx := context.Background()
	_, e := s.transcribeFile(ctx, broken, uid(), input, nil)
	if e == nil || e.Error() != "text_conversion_failed" {
		t.Fatal("missing converter failure")
	}
	if count(t, s, "SELECT count(*) FROM transcriptions") != 0 {
		t.Fatal("failed job committed")
	}
	mustOK(t, s.recover())
	id, e := s.lastInterrupted()
	mustOK(t, e)
	mustOK(t, s.retry(ctx, resources, id))
	if count(t, s, "SELECT count(*) FROM transcriptions WHERE length(raw_text)>0") != 1 || count(t, s, "SELECT count(*) FROM recording_commits") != 1 {
		t.Fatal("failed recovery ownership")
	}
}
