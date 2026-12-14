//go:build !darwin

package main

// The Sherpa worker already performs language and emoji conversion.
func (s *store) finalizeASR(_ string, text string, _ options) (string, error) {
	return s.applyDictionary(text)
}
