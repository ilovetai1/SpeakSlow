package main

import "strings"

type outputSettings struct {
	paste, enter bool
}

// Read both switches from one SQLite snapshot. v2 enables paste unless the
// stored value is literal false, and enables automatic Return only for true.
func (s *store) outputSettings() (outputSettings, error) {
	var paste, enter string
	err := s.QueryRow(`SELECT
		coalesce((SELECT value FROM settings WHERE key='paste_after_transcription'),'true'),
		coalesce((SELECT value FROM settings WHERE key='auto_enter_after_paste'),'false')`).Scan(&paste, &enter)
	if err != nil {
		return outputSettings{}, err
	}
	return outputSettings{paste: strings.Trim(paste, " \t\r\n") != "false", enter: strings.Trim(enter, " \t\r\n") == "true"}, nil
}
