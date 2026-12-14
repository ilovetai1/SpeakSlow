package main

import "testing"

func TestOutputSettingsFollowV2JSONSwitches(t *testing.T) {
	s := testStore(t)
	check := func(paste, enter bool) {
		t.Helper()
		got, err := s.outputSettings()
		mustOK(t, err)
		if got.paste != paste || got.enter != enter {
			t.Fatalf("paste=%t enter=%t", got.paste, got.enter)
		}
	}
	check(true, false)
	mustOK(t, s.set("auto_enter_after_paste", true))
	check(true, true)
	mustOK(t, s.set("paste_after_transcription", false))
	check(false, true)
	mustOK(t, s.set("auto_enter_after_paste", "true"))
	check(false, false)
	mustOK(t, s.set("paste_after_transcription", "false"))
	check(true, false)
	_, err := s.Exec("UPDATE settings SET value='bad-json' WHERE key='auto_enter_after_paste'")
	mustOK(t, err)
	check(true, false) // v2 returns undecodable values as strings
	_, err = s.Exec("DROP TABLE settings")
	mustOK(t, err)
	if _, err := s.outputSettings(); err == nil {
		t.Fatal("unreadable settings not reported")
	}
}
