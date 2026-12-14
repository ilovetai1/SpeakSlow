package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"sort"
	"strings"
	"unicode/utf16"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

var bundleIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+(?:\.[a-zA-Z0-9_-]+)+$`)
var scopedTermPattern = regexp.MustCompile(`^[\pL\pM_-]{2,40}$`)

type storedScopedRule struct {
	ID                    *string
	Original, Replacement string
	Enabled               *bool
	Revision              *float64
	Scope                 struct{ Kind, BundleID string }
}

func (r storedScopedRule) valid() bool {
	return r.ID != nil && r.Revision != nil && math.Trunc(*r.Revision) == *r.Revision && r.Enabled != nil &&
		scopedTermPattern.MatchString(r.Original) && scopedTermPattern.MatchString(r.Replacement) &&
		r.Scope.Kind == "app" && bundleIDPattern.MatchString(r.Scope.BundleID)
}

type wordRule struct{ Original, Replacement string }

type vocabulary struct {
	bundle string
	rules  []wordRule
	issue  string
}

func allowedBundle(r settingsReader, bundle string) (string, error) {
	if !bundleIDPattern.MatchString(bundle) || bundle == "com.speakslow.app" || bundle == "com.speakslow.v3.candidate" {
		return "", nil
	}
	var deny any
	if err := readSetting(r, "context_app_denylist", &deny); err != nil {
		return "", err
	}
	if items, ok := deny.([]any); ok {
		n := 0
		for _, item := range items {
			if id, ok := item.(string); ok {
				if id == bundle {
					return "", nil
				}
				n++
				if n == 100 {
					break
				}
			}
		}
	}
	return bundle, nil
}

func (s *store) vocabulary(ctx context.Context, bundle string) (v vocabulary, err error) {
	if bundle == "" {
		return v, nil
	}
	tx, err := s.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return v, err
	}
	defer tx.Rollback()
	v.bundle, err = allowedBundle(tx, bundle)
	if err != nil || v.bundle == "" {
		return v, err
	}
	var raw sql.NullString
	err = tx.QueryRowContext(ctx, "SELECT value FROM settings WHERE key='scoped_dictionary_rules_v1'").Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	var doc struct {
		Version int
		Rules   []storedScopedRule
	}
	invalid := "此 App 的字典資料無效，已使用通用字典"
	if json.Unmarshal([]byte(raw.String), &doc) != nil || doc.Version != 1 || doc.Rules == nil {
		v.issue = invalid
		return v, nil
	}
	for _, r := range doc.Rules {
		if !r.valid() {
			v.rules = nil
			v.issue = invalid
			return v, nil
		}
		if *r.Enabled && r.Scope.BundleID == v.bundle {
			v.rules = append(v.rules, wordRule{r.Original, r.Replacement})
		}
	}
	if len(v.rules) == 0 {
		return v, nil
	}
	rows, err := tx.QueryContext(ctx, "SELECT original,replacement FROM dictionary WHERE enabled=1 AND original<>'' ORDER BY LENGTH(original) DESC,id")
	if err != nil {
		return v, err
	}
	defer rows.Close()
	lower := cases.Lower(language.Und)
	appTerms := map[string]bool{}
	for _, rule := range v.rules {
		appTerms[lower.String(rule.Original)] = true
	}
	for rows.Next() {
		var rule wordRule
		if err = rows.Scan(&rule.Original, &rule.Replacement); err != nil {
			return v, err
		}
		if !appTerms[lower.String(rule.Original)] {
			v.rules = append(v.rules, rule)
		}
	}
	return v, rows.Err()
}

func utf16Length(s string) int {
	size := 0
	for _, r := range s {
		size += utf16.RuneLen(r)
	}
	return size
}

// v2 uses sequential global substitutions unless at least one active app rule
// matches. With app rules, the longest original wins in one replacement pass.
func (s *store) replaceWords(text string, v vocabulary) (string, error) {
	if len(v.rules) == 0 {
		return s.applyDictionary(text)
	}
	sort.SliceStable(v.rules, func(i, j int) bool { return utf16Length(v.rules[i].Original) > utf16Length(v.rules[j].Original) })
	lower := cases.Lower(language.Und)
	replacements := map[string]string{}
	parts := make([]string, 0, len(v.rules))
	for _, r := range v.rules {
		key := lower.String(r.Original)
		if _, exists := replacements[key]; !exists {
			replacements[key] = r.Replacement
			parts = append(parts, regexp.QuoteMeta(r.Original))
		}
	}
	pattern, err := regexp.Compile("(?i)" + strings.Join(parts, "|"))
	if err != nil {
		return "", errors.New("invalid_dictionary_entry")
	}
	return pattern.ReplaceAllStringFunc(text, func(match string) string {
		if repl, ok := replacements[lower.String(match)]; ok {
			return repl
		}
		for _, r := range v.rules {
			if strings.EqualFold(r.Original, match) {
				return r.Replacement
			}
		}
		return match
	}), nil
}

var writingProfiles = map[string]string{
	"neutral": "",
	"message": "使用訊息的自然、精簡語氣，保留原意與中英混用。",
	"email":   "使用郵件的清楚、禮貌語氣與段落，不新增收件人、署名、事實或標題。",
	"note":    "整理成易讀的筆記段落，只使用原文已有的資訊。",
}

func writingInstruction(r settingsReader, bundle, instruction string) (string, error) {
	profile := "neutral"
	if err := readSetting(r, "writing_profile", &profile); err != nil {
		return "", err
	}
	if profile == "auto" {
		id, err := allowedBundle(r, bundle)
		if err != nil {
			return "", err
		}
		var mappings map[string]string
		if id != "" {
			if err = readSetting(r, "writing_profile_apps", &mappings); err != nil {
				return "", err
			}
		}
		profile = mappings[id]
	}
	if style := writingProfiles[profile]; style != "" {
		return instruction + "\n寫作格式：" + style + "不得改變數字、日期、人名、否定或技術術語。", nil
	}
	return instruction, nil
}

type writingPreferences struct {
	Profile     string            `json:"profile"`
	Apps        map[string]string `json:"apps"`
	Instruction string            `json:"instruction"`
}

func (s *store) writingPreferences() (writingPreferences, error) {
	p := writingPreferences{Profile: "neutral", Instruction: polishInstruction, Apps: map[string]string{}}
	tx, err := s.Begin()
	if err != nil {
		return p, err
	}
	defer tx.Rollback()
	for _, setting := range []struct {
		key   string
		value any
	}{{"writing_profile", &p.Profile}, {"writing_profile_apps", &p.Apps}, {"transcript_polishing_prompt", &p.Instruction}} {
		if err := readSetting(tx, setting.key, setting.value); err != nil {
			return p, err
		}
	}
	return p, nil
}

func (s *store) saveWritingPreferences(p writingPreferences) error {
	p.Instruction = strings.TrimSpace(p.Instruction)
	if p.Instruction == "" {
		return errors.New("polishing_prompt_invalid")
	}
	if _, ok := writingProfiles[p.Profile]; !ok && p.Profile != "auto" {
		return errors.New("writing_profile_invalid")
	}
	if p.Apps == nil {
		return errors.New("writing_profile_invalid")
	}
	for id, profile := range p.Apps {
		if _, ok := writingProfiles[profile]; !ok || !bundleIDPattern.MatchString(id) {
			return errors.New("writing_profile_invalid")
		}
	}
	tx, err := s.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, setting := range []struct {
		key   string
		value any
	}{{"writing_profile", p.Profile}, {"writing_profile_apps", p.Apps}, {"transcript_polishing_prompt", p.Instruction}} {
		if err := writeSetting(tx, setting.key, setting.value); err != nil {
			return err
		}
	}
	return tx.Commit()
}
