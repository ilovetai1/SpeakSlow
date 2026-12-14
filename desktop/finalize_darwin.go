package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// JavaScript's whitespace includes Unicode spaces and the byte-order mark.
const emojiSpace = `\t-\r\p{Zs}\x{2028}\x{2029}\x{FEFF}`

var emojiSuffix = regexp.MustCompile(`(?i)[表錶]情|符號|emoji`)

func (s *store) editEmoji(old, name, value string, remove bool) error {
	tx, err := s.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	aliases := map[string]string{}
	if err = readSetting(tx, "custom_emojis", &aliases); err != nil {
		return err
	}
	if aliases == nil {
		aliases = map[string]string{}
	}
	if old != "" {
		if _, ok := aliases[old]; !ok {
			return errors.New("emoji_alias_missing")
		}
		delete(aliases, old)
	}
	if !remove {
		name = strings.TrimSpace(name)
		if name == "" || value == "" {
			return errors.New("emoji_alias_invalid")
		}
		if _, exists := aliases[name]; exists {
			return errors.New("emoji_alias_exists")
		}
		aliases[name] = value
	}
	saved, err := json.Marshal(aliases)
	if err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO settings(key,value) VALUES('custom_emojis',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=CURRENT_TIMESTAMP", string(saved)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *store) voiceEmoji(resources, text string) (string, error) {
	if !emojiSuffix.MatchString(text) {
		return text, nil
	}
	data, err := os.ReadFile(filepath.Join(resources, "builtinEmojis.json"))
	if err != nil {
		return "", err
	}
	var aliases map[string]string
	if err = json.Unmarshal(data, &aliases); err != nil {
		return "", err
	}
	var custom map[string]string
	if err = s.setting("custom_emojis", &custom); err != nil {
		return "", err
	}
	for k, v := range custom {
		aliases[k] = v
	}
	keys := make([]string, 0, len(aliases))
	for k := range aliases {
		if k != "" {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return text, nil
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) > len(keys[j])
		}
		return keys[i] < keys[j]
	})
	for i := range keys {
		keys[i] = regexp.QuoteMeta(keys[i])
	}
	re, err := regexp.Compile(`(?i)[，、` + emojiSpace + `]?(` + strings.Join(keys, "|") + `)[。，、！？` + emojiSpace + `]{0,3}的?(?:[表錶]情符號|[表錶]情|符號|emoji)[。，、！？` + emojiSpace + `]?`)
	if err != nil {
		return "", errors.New("invalid_emoji_aliases")
	}
	var out strings.Builder
	last := 0
	for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
		replacement, ok := aliases[text[m[2]:m[3]]]
		if !ok {
			continue
		}
		out.WriteString(text[last:m[0]])
		out.WriteString(replacement)
		last = m[1]
	}
	if last == 0 {
		return text, nil
	}
	out.WriteString(text[last:])
	return out.String(), nil
}

func (s *store) finalizeASR(resources, text string, o options) (string, error) {
	text, err := s.voiceEmoji(resources, text)
	if err != nil {
		return "", err
	}
	text, err = o.convertOutput(text)
	if err != nil {
		return "", err
	}
	if o.fileInput && o.convertTraditional && o.language == "zh-TW" {
		text = strings.ReplaceAll(text, "賬", "帳")
	}
	return s.replaceWords(text, o.words)
}
