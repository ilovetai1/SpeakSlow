package main

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestRecordingShortcutSettings(t *testing.T) {
	s := testStore(t)
	check := func(trigger string, enabled bool) {
		t.Helper()
		actual, on, err := s.recordingShortcut()
		if err != nil || actual != trigger || on != enabled {
			t.Fatalf("shortcut: %q enabled=%t error=%v", actual, on, err)
		}
	}
	check("candidate", true)
	mustOK(t, s.set("typeless_trigger", "unknown-v2"))
	state := map[string]any{recordingAction: false, "copy-last": false, "show-window": true, "custom": []any{"one", "two"}}
	mustOK(t, s.set("hotkey_enabled", state))
	check("default", false)
	mustOK(t, s.saveRecordingShortcut("f9", true))
	check("f9", true)
	var saved map[string]any
	mustOK(t, s.setting("hotkey_enabled", &saved))
	state[recordingAction] = true
	if !reflect.DeepEqual(saved, state) {
		t.Fatal("unrelated action flags changed")
	}
	if err := s.saveRecordingShortcut("bogus", false); err == nil {
		t.Fatal("invalid preset accepted")
	}
	_, err := s.Exec("CREATE TRIGGER reject_key BEFORE UPDATE OF value ON settings WHEN NEW.key='typeless_trigger' BEGIN SELECT RAISE(ABORT,'fixture'); END")
	mustOK(t, err)
	if err = s.saveRecordingShortcut("f8", false); err == nil {
		t.Fatal("failed write reported success")
	}
	check("f9", true)
	mustOK(t, s.set("hotkey_enabled", map[string]any{recordingAction: "false"}))
	check("f9", true)
	mustOK(t, s.set("hotkey_enabled", nil))
	check("f9", true)
	mustOK(t, s.set("hotkey_enabled", json.Number("1")))
	if _, _, err = s.recordingShortcut(); err == nil {
		t.Fatal("invalid settings reported success")
	}
}

func TestCopyShortcutTransaction(t *testing.T) {
	s := testStore(t)
	check := func(key string, enabled bool) {
		t.Helper()
		k, on, err := s.copyShortcut()
		if err != nil || k != key || on != enabled {
			t.Fatalf("copy shortcut: %q enabled=%t error=%v", k, on, err)
		}
	}
	check("", false)
	mustOK(t, s.saveRecordingShortcut("altRight", true))
	check("", false)
	mustOK(t, s.set("hotkey_enabled", map[string]bool{copyAction: true}))
	check("", false)
	mustOK(t, s.set("custom_hotkeys", map[string]any{"show-window": "F12", copyAction: "F9"}))
	check("F9", true)
	mustOK(t, s.set("hotkey_enabled", map[string]bool{recordingAction: true}))
	check("F9", false)
	mustOK(t, s.set("hotkey_enabled", map[string]bool{recordingAction: false, copyAction: false}))
	check("F9", false)
	mustOK(t, s.saveCopyShortcut("Alt+F12", true))
	check("Alt+F12", true)
	var keys map[string]string
	mustOK(t, s.setting("custom_hotkeys", &keys))
	_, on, err := s.recordingShortcut()
	mustOK(t, err)
	if on || keys["show-window"] != "F12" {
		t.Fatal("unrelated shortcuts changed")
	}
	_, err = s.Exec("CREATE TRIGGER reject_flag BEFORE UPDATE ON settings WHEN NEW.key='hotkey_enabled' BEGIN SELECT RAISE(ABORT,'fixture'); END")
	mustOK(t, err)
	if err = s.saveCopyShortcut("F10", false); err == nil {
		t.Fatal("write failure hidden")
	}
	check("Alt+F12", true)
}
