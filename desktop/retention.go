package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type retentionRun struct {
	now     time.Time
	days    float64
	Removed int  `json:"removed"`
	Failed  int  `json:"failed"`
	Invalid bool `json:"invalid"`
}

var decimalRetention = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

func (s *store) retentionDays() (float64, error) {
	var raw sql.NullString
	err := s.QueryRow("SELECT value FROM settings WHERE key='audio_retention_days'").Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return 30, nil
	}
	if err != nil {
		return 0, err
	}
	value := strings.TrimSpace(raw.String)
	if value == "null" {
		return 0, nil
	}
	if strings.HasPrefix(value, "\"") {
		var str string
		if err = json.Unmarshal([]byte(value), &str); err != nil {
			return 0, errors.New("invalid_retention_days")
		}
		value = strings.TrimSpace(str)
	}
	if value == "" {
		return 0, nil
	}
	if !decimalRetention.MatchString(value) {
		return 0, errors.New("invalid_retention_days")
	}
	days, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(days) || math.IsInf(days, 0) {
		return 0, errors.New("invalid_retention_days")
	}
	return max(0, days), nil
}

func (s *store) setRetentionDays(days int) error {
	switch days {
	case 0, 7, 30, 90:
		return s.set("audio_retention_days", days)
	}
	return errors.New("invalid_retention_days")
}

func (s *store) beginRetention(now time.Time) *retentionRun {
	days, err := s.retentionDays()
	return &retentionRun{now: now, days: days, Invalid: err != nil}
}

// Only the committed WAV in the active profile's own capture directory is
// subject to the v2 startup policy. Imported media remains a separate archive.
func (r *retentionRun) expire(dir *os.Root, name string, info os.FileInfo, reference, profile string) {
	if r == nil || r.Invalid || r.days <= 0 || r.now.Sub(info.ModTime()).Hours()/24 <= r.days {
		return
	}
	path := filepath.Clean(reference)
	parent := filepath.Dir(path)
	if filepath.Base(path) != name || filepath.Base(parent) != "audio" {
		return
	}
	if filepath.Dir(parent) != profile {
		recorded, err := os.Stat(filepath.Dir(parent))
		if err != nil {
			return
		}
		active, err := os.Stat(profile)
		if err != nil || !os.SameFile(active, recorded) {
			return
		}
	}
	if err := removeOwnedAudio(dir, name, info); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			r.Failed++
		}
		return
	}
	r.Removed++
}
