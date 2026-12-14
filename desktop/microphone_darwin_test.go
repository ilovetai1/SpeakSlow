package main

import "testing"

func TestMacMicrophonePreference(t *testing.T) {
	s := testStore(t)
	check := func(uid string, legacy bool) options {
		t.Helper()
		o, e := s.options()
		mustOK(t, e)
		if o.mic != uid || o.legacyMic != legacy {
			t.Fatalf("unexpected input selection; legacy=%t", o.legacyMic)
		}
		return o
	}
	check("", false)
	mustOK(t, s.set("mic_device_id", "default"))
	check("", false)
	mustOK(t, s.set("mic_device_id", "v2-browser-opaque-id"))
	check("", true)
	mustOK(t, s.set("v3_microphone_uid", ""))
	check("", false)
	mustOK(t, s.set("v3_microphone_uid", "native-a"))
	recording := check("native-a", false)
	mustOK(t, s.set("v3_microphone_uid", "native-b"))
	check("native-b", false)
	if recording.mic != "native-a" {
		t.Fatal("selection changed in the active job")
	}
	_, e := s.Exec("UPDATE settings SET value='unquoted-legacy-native' WHERE key='v3_microphone_uid'")
	mustOK(t, e)
	check("unquoted-legacy-native", false)
}
