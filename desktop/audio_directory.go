package main

import (
	"errors"
	"os"
)

// Open the actual profile-owned directory once; recovery, capture and
// expiration then operate relative to this handle.
func openAudioDirectory(profile string, create bool) (*os.Root, error) {
	root, err := os.OpenRoot(profile)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if create {
		if err = root.Mkdir("audio", 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	info, err := root.Lstat("audio")
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("invalid_audio_directory")
	}
	dir, err := root.OpenRoot("audio")
	if err != nil {
		return nil, err
	}
	actual, err := dir.Stat(".")
	if err != nil || !os.SameFile(info, actual) {
		dir.Close()
		if err != nil {
			return nil, err
		}
		return nil, errors.New("audio_directory_changed")
	}
	return dir, nil
}

func removeOwnedAudio(dir *os.Root, name string, expected os.FileInfo) error {
	actual, err := dir.Lstat(name)
	if err != nil {
		return err
	}
	if !actual.Mode().IsRegular() || !os.SameFile(actual, expected) ||
		actual.Size() != expected.Size() || !actual.ModTime().Equal(expected.ModTime()) {
		return errors.New("recording_changed")
	}
	return dir.Remove(name)
}
