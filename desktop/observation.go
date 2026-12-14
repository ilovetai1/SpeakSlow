package main

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

const learningEnabled = "local_correction_learning_enabled"
const learningExclusions = "context_app_denylist"
const observationLifetime = 15 * time.Second

type observationSettings struct {
	Enabled  bool     `json:"enabled"`
	Excluded []string `json:"excluded"`
}

// Read the literal boolean. A missing opt-in is disabled. An unreadable policy
// must not allow a field read.
func observationPolicy(r settingsReader) (observationSettings, error) {
	p := observationSettings{Excluded: []string{}}
	if err := readSetting(r, learningEnabled, &p.Enabled); err != nil {
		return p, err
	}
	if err := readSetting(r, learningExclusions, &p.Excluded); err != nil {
		return p, err
	}
	if p.Excluded == nil || len(p.Excluded) > 100 {
		return p, errors.New("invalid_learning_exclusions")
	}
	return p, nil
}
func (p observationSettings) permits(bundle string) bool {
	return p.Enabled && bundleIDPattern.MatchString(bundle) && bundle != "com.speakslow.app" && bundle != "com.speakslow.v3.candidate" && !slices.Contains(p.Excluded, bundle)
}
func (s *store) observationSettings() (observationSettings, error) {
	tx, err := s.Begin()
	if err != nil {
		return observationSettings{}, err
	}
	defer tx.Rollback()
	return observationPolicy(tx)
}
func (s *store) observationPermitted(bundle string) (bool, error) {
	var on bool
	if err := s.setting(learningEnabled, &on); err != nil || !on {
		return false, err
	}
	p, err := s.observationSettings()
	return err == nil && p.permits(bundle), err
}

func (s *store) saveObservationSettings(on bool, ids []string) error {
	if ids == nil || len(ids) > 100 {
		return errors.New("invalid_learning_exclusions")
	}
	for _, id := range ids {
		if !bundleIDPattern.MatchString(id) {
			return errors.New("invalid_learning_exclusions")
		}
	}
	tx, err := s.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = writeSetting(tx, learningExclusions, ids); err != nil {
		return err
	}
	if err = writeSetting(tx, learningEnabled, on); err != nil {
		return err
	}
	return tx.Commit()
}

type wordSpan struct{ start, end int } // UTF-16 offsets from the system word tokenizer

func eligibleCorrectionText(s string) bool {
	return s != "" && utf8.RuneCountInString(s) <= 500 &&
		strings.IndexFunc(s, func(r rune) bool { return unicode.IsDigit(r) || r == '\n' || r == '\r' }) < 0
}

func changedWord(before, after string, words func(string) []wordSpan) (wordRule, bool) {
	var empty wordRule
	if before == after || !eligibleCorrectionText(before) || !eligibleCorrectionText(after) {
		return empty, false
	}
	a, b := []rune(before), []rune(after)
	head, tail := 0, 0
	for head < min(len(a), len(b)) && a[head] == b[head] {
		head++
	}
	for tail < min(len(a), len(b))-head && a[len(a)-1-tail] == b[len(b)-1-tail] {
		tail++
	}
	from, to := string(a[head:len(a)-tail]), string(b[head:len(b)-tail])
	if !scopedTermPattern.MatchString(from) || !scopedTermPattern.MatchString(to) {
		begin := utf16Length(string(a[:head]))
		end := begin + utf16Length(from)
		ua, ub := utf16.Encode(a), utf16.Encode(b)
		for _, w := range words(before) {
			if w.start > begin || w.end < end {
				continue
			}
			last := w.end + len(ub) - len(ua)
			if last < w.start || last > len(ub) || w.start < 0 || w.end > len(ua) {
				return empty, false
			}
			from, to = string(utf16.Decode(ua[w.start:w.end])), string(utf16.Decode(ub[w.start:last]))
			if !scopedTermPattern.MatchString(from) || !scopedTermPattern.MatchString(to) ||
				string(utf16.Decode(ua[:w.start]))+to+string(utf16.Decode(ua[w.end:])) != after {
				return empty, false
			}
			return wordRule{from, to}, true
		}
		return empty, false
	}
	if len(words(from)) != 1 || len(words(to)) != 1 {
		return empty, false
	}
	ra := []rune(from)
	for i := 1; i < len(ra)-2; i++ {
		if strings.Contains(to, string(ra[i:i+2])) {
			return empty, false
		}
	}
	return wordRule{from, to}, true
}

type fieldPosition struct{ Count, Start, Length int }

func (p fieldPosition) valid() bool {
	return p.Start >= 0 && p.Length >= 0 && p.Start <= p.Count && p.Length <= p.Count-p.Start
}

// The bridge binds all operations to the original process, editable field and
// window. No API for reading the full field value is exposed to this state machine.
type correctionField interface {
	position() (fieldPosition, bool)
	text(start, length int) (string, bool)
}
type correctionWatch struct {
	expected, bundle, before, after string
	start, originalCount            int
	proven                          bool
	deadline                        time.Time
}

func boundedText(f correctionField, start, length int) (string, bool) {
	if length == 0 {
		return "", true
	}
	s, ok := f.text(start, length)
	return s, ok && utf16Length(s) == length
}
func anchors(f correctionField, count, start, length int) (string, string, bool) {
	left := min(50, start)
	before, ok := boundedText(f, start-left, left)
	if !ok {
		return "", "", false
	}
	end := start + length
	after, ok := boundedText(f, end, min(50, count-end))
	return before, after, ok
}
func prepareWatch(f correctionField, bundle, expected string, now time.Time) (*correctionWatch, string) {
	if !eligibleCorrectionText(expected) {
		return nil, "ineligible"
	}
	p, ok := f.position()
	if !ok || !p.valid() {
		return nil, "unavailable"
	}
	before, after, ok := anchors(f, p.Count, p.Start, p.Length)
	if !ok {
		return nil, "unavailable"
	}
	confirmed, ok := f.position()
	if !ok || confirmed != p {
		return nil, "unavailable"
	}
	length := utf16Length(expected)
	if p.Count-p.Length > int(^uint(0)>>1)-length {
		return nil, "ineligible"
	}
	return &correctionWatch{expected: expected, bundle: bundle, before: before, after: after, start: p.Start, originalCount: p.Count - p.Length + length, deadline: now.Add(observationLifetime)}, "prepared"
}

// The first sample proves the insertion. Later samples may differ only within
// the anchored span. The first observed edit ends this watch, eligible or not.
func (w *correctionWatch) sample(f correctionField, now time.Time, words func(string) []wordSpan) (string, wordRule) {
	var empty wordRule
	if !now.Before(w.deadline) {
		return "expired", empty
	}
	p, ok := f.position()
	if !ok || !p.valid() {
		return "unavailable", empty
	}
	length := utf16Length(w.expected)
	if !w.proven {
		if p.Count != w.originalCount || p.Length != 0 || p.Start != w.start+length {
			return "unproven", empty
		}
	} else {
		delta := p.Count - w.originalCount
		if delta < -length || delta > 1000-length {
			return "unproven", empty
		}
		length += delta
	}
	if w.start > p.Count || length > p.Count-w.start || p.Start < w.start || p.Start+p.Length > w.start+length {
		return "unproven", empty
	}
	before, after, ok := anchors(f, p.Count, w.start, length)
	if !ok || before != w.before || after != w.after {
		return "unproven", empty
	}
	span, ok := boundedText(f, w.start, length)
	if !ok || utf8.RuneCountInString(span) > 500 {
		return "unproven", empty
	}
	confirmed, ok := f.position()
	if !ok || p != confirmed {
		return "unproven", empty
	}
	if !w.proven {
		if span != w.expected {
			return "unproven", empty
		}
		w.proven = true
		w.deadline = now.Add(observationLifetime)
	}
	if span == w.expected {
		return "observing", empty
	}
	pair, ok := changedWord(w.expected, span, words)
	if !ok {
		return "ineligible", empty
	}
	return "edited", pair
}

func (s *store) addObservedPair(bundle string, pair wordRule, deadline time.Time) (string, error) {
	if !scopedTermPattern.MatchString(pair.Original) || !scopedTermPattern.MatchString(pair.Replacement) || pair.Original == pair.Replacement {
		return "ineligible", nil
	}
	tx, err := s.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	p, err := observationPolicy(tx)
	if err != nil {
		return "", err
	}
	if !p.permits(bundle) {
		return "off", nil
	}
	now := time.Now()
	q, cs, err := activeCorrections(tx, now)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(cs, func(c correction) bool {
		return c.State == "pending" && c.BundleID == bundle && c.Original == pair.Original && c.Replacement == pair.Replacement
	})
	if i >= 0 {
		var obj map[string]json.RawMessage
		if err = json.Unmarshal(q.rows[i], &obj); err != nil {
			return "", err
		}
		if cs[i].Count == int(^uint(0)>>1) {
			return "", errLearningStore
		}
		obj["count"], _ = json.Marshal(cs[i].Count + 1)
		q.rows[i], err = json.Marshal(obj)
	} else {
		if len(cs) >= 100 {
			return "full", nil
		}
		var raw json.RawMessage
		raw, err = json.Marshal(map[string]any{"id": uid(), "bundleId": bundle, "original": pair.Original, "replacement": pair.Replacement, "state": "pending", "count": 1, "createdAt": now.UnixMilli()})
		q.rows = append(q.rows, raw)
	}
	if err != nil {
		return "", err
	}
	if err = q.save(tx); err != nil {
		return "", err
	}
	if !time.Now().Before(deadline) {
		return "expired", nil
	}
	return "added", tx.Commit()
}

type correctionMonitor struct {
	suppressed bool // An explicit stop still applies this session if SQLite cannot save it.
	watch      *correctionWatch
	status     string
}

func (m *correctionMonitor) stop() {
	m.watch = nil
	if m.status == "prepared" || m.status == "observing" {
		m.status = "stopped"
	}
}
func (m *correctionMonitor) prepare(s *store, bundle, expected string, f correctionField) bool {
	m.stop()
	if m.suppressed {
		return false
	}
	allowed, err := s.observationPermitted(bundle)
	if err != nil {
		m.status = "policy_error"
		return false
	}
	if !allowed {
		m.status = "off"
		return false
	}
	m.watch, m.status = prepareWatch(f, bundle, expected, time.Now())
	return m.watch != nil
}
func (m *correctionMonitor) poll(s *store, f correctionField, clock func() time.Time, words func(string) []wordSpan, valid func() bool) bool {
	w := m.watch
	if m.suppressed || w == nil || !valid() {
		m.stop()
		return false
	}
	allowed, err := s.observationPermitted(w.bundle)
	if err != nil {
		m.watch = nil
		m.status = "policy_error"
		return false
	}
	if !allowed {
		m.watch = nil
		m.status = "off"
		return false
	}
	cutoff := w.deadline
	state, pair := w.sample(f, clock(), words)
	if m.watch != w {
		return false
	}
	if !clock().Before(cutoff) {
		m.watch = nil
		m.status = "expired"
		return false
	}
	if !valid() {
		m.stop()
		return false
	}
	m.status = state
	if state == "observing" {
		return true
	}
	m.watch = nil
	if state == "edited" {
		m.status, err = s.addObservedPair(w.bundle, pair, w.deadline)
		if err != nil {
			m.status = "failed"
		}
	}
	return false
}

func (m *correctionMonitor) configure(s *store, on bool, ids []string) error {
	m.stop()
	if !on {
		m.suppressed = true
	}
	if err := s.saveObservationSettings(on, ids); err != nil {
		if !on {
			m.status = "off_unsaved"
		}
		return err
	}
	m.suppressed = false
	m.status = ""
	return nil
}
