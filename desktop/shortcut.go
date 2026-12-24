package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
)

const recordingAction = "typeless-recording"

func knownTrigger(trigger string) bool {
	switch trigger {
	case "candidate", "default", "altRight", "ctrlRight", "f8", "f9", "f10":
		return true
	}
	return false
}
func (s *store) recordingShortcut() (trigger string, enabled bool, err error) {
	trigger = "candidate"
	if err = s.setting("typeless_trigger", &trigger); err != nil {
		return "", false, err
	}
	if !knownTrigger(trigger) {
		trigger = "default"
	} // v2 resolves unknown preset IDs to its right-side keys.
	enabled, err = s.shortcutEnabled(recordingAction)
	return trigger, enabled, err
}

func (s *store) shortcutEnabled(action string) (bool, error) {
	var states map[string]json.RawMessage
	if err := s.setting("hotkey_enabled", &states); err != nil {
		return false, err
	}
	return !bytes.Equal(bytes.TrimSpace(states[action]), []byte("false")), nil
}

func updateActionSetting(tx *sql.Tx, key, action string, value json.RawMessage) error {
	var states map[string]json.RawMessage
	if err := readSetting(tx, key, &states); err != nil {
		return err
	}
	if states == nil {
		states = map[string]json.RawMessage{}
	}
	states[action] = value
	return writeSetting(tx, key, states)
}

const copyAction = "copy-last"

func (s *store) copyShortcut() (string, bool, error) {
	var keys map[string]json.RawMessage
	if err := s.setting("custom_hotkeys", &keys); err != nil {
		return "", false, err
	}
	var key string
	if value, ok := keys[copyAction]; ok {
		if err := json.Unmarshal(value, &key); err != nil {
			return "", false, err
		}
	}
	// A missing switch must never reserve another app's shortcut at launch.
	var states map[string]json.RawMessage
	if err := s.setting("hotkey_enabled", &states); err != nil {
		return "", false, err
	}
	return key, key != "" && bytes.Equal(bytes.TrimSpace(states[copyAction]), []byte("true")), nil
}

func (s *store) saveCopyShortcut(key string, enabled bool) error {
	tx, err := s.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	keyJSON, err := json.Marshal(key)
	if err != nil {
		return err
	}
	if err = updateActionSetting(tx, "custom_hotkeys", copyAction, keyJSON); err != nil {
		return err
	}
	flag, _ := json.Marshal(enabled)
	if err = updateActionSetting(tx, "hotkey_enabled", copyAction, flag); err != nil {
		return err
	}
	return tx.Commit()
}

// Preserve every other action's v2 switch, even ones this candidate does not
// register. The chosen trigger and its switch become visible together.
func (s *store) saveRecordingShortcut(trigger string, enabled bool) error {
	if !knownTrigger(trigger) {
		return errors.New("invalid_recording_shortcut")
	}
	tx, e := s.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	flag, _ := json.Marshal(enabled)
	if e = updateActionSetting(tx, "hotkey_enabled", recordingAction, flag); e != nil {
		return e
	}
	if e = writeSetting(tx, "typeless_trigger", trigger); e != nil {
		return e
	}
	return tx.Commit()
}
