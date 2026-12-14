package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

const stageOwner = ".import-owner"

type macImportStage struct {
	dir      string
	handle   *os.File
	identity os.FileInfo
	payload  os.FileInfo
}

// The OS releases the lock on process death. The marker binds this private
// directory and its payload inode to this destination before any data is copied.
func (m *macImportStage) marker(key string) []byte {
	a, b := m.identity.Sys().(*syscall.Stat_t), m.payload.Sys().(*syscall.Stat_t)
	return []byte(fmt.Sprintf("SpeakSlow import v1\n%s\n%d:%d/%d\n", key, a.Dev, a.Ino, b.Ino))
}

func lockImportDirectory(path string) (*macImportStage, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 {
		return nil, errUnknownStage
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	actual, err := f.Stat()
	if err != nil || !os.SameFile(actual, info) {
		f.Close()
		return nil, errUnknownStage
	}
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, errImportBusy
		}
		return nil, err
	}
	return &macImportStage{dir: path, handle: f, identity: actual}, nil
}

func (m *macImportStage) stillOwnsDirectory() bool {
	now, err := os.Lstat(m.dir)
	return err == nil && os.SameFile(m.identity, now)
}

func (m *macImportStage) cleanup(published bool) error {
	defer m.handle.Close()
	if !m.stillOwnsDirectory() {
		return errUnknownStage
	}
	data := filepath.Join(m.dir, "data")
	if !published {
		now, err := os.Lstat(data)
		if err != nil || !os.SameFile(m.payload, now) {
			return errUnknownStage
		}
		if err = os.RemoveAll(data); err != nil {
			return err
		}
	}
	if err := os.Remove(filepath.Join(m.dir, stageOwner)); err != nil {
		return err
	}
	return os.Remove(m.dir) // never recursively remove other top-level entries
}

func beginImportStage(parent, dest string) (importStage, error) {
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(dest)))
	base := filepath.Join(parent, ".v3-import-"+key)
	initDir, err := os.MkdirTemp(parent, ".v3-import-init-")
	if err != nil {
		return importStage{}, err
	}
	m, err := lockImportDirectory(initDir)
	if err != nil {
		os.Remove(initDir)
		return importStage{}, err
	}
	// An init directory never contains user data. Publish its ownership and
	// lock together so a concurrent importer cannot mistake it for an orphan.
	claimed := false
	defer func() {
		if !claimed {
			m.handle.Close()
			os.RemoveAll(initDir)
		}
	}()
	data := filepath.Join(initDir, "data")
	if err = os.Mkdir(data, 0700); err != nil {
		return importStage{}, err
	}
	if m.payload, err = os.Lstat(data); err != nil {
		return importStage{}, err
	}
	if err = os.WriteFile(filepath.Join(initDir, stageOwner), m.marker(key), 0600); err != nil {
		return importStage{}, err
	}
	for slot := 0; ; slot++ {
		claim := base
		if slot > 0 {
			claim = fmt.Sprintf("%s-%d", base, slot)
		}
		if err = publishNewPath(initDir, claim); err == nil {
			claimed = true
			m.dir = claim
			return importStage{path: filepath.Join(claim, "data"), cleanup: m.cleanup}, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return importStage{}, err
		}
		old, e := adoptImportStage(claim, key)
		if errors.Is(e, errUnknownStage) || errors.Is(e, os.ErrNotExist) {
			continue
		}
		return old, e
	}
}

func adoptImportStage(claim, key string) (importStage, error) {
	old, err := lockImportDirectory(claim)
	if err != nil {
		return importStage{}, err
	}
	accepted := false
	defer func() {
		if !accepted {
			old.handle.Close()
		}
	}()
	data := filepath.Join(claim, "data")
	old.payload, err = os.Lstat(data)
	if err != nil || !old.payload.IsDir() || !old.stillOwnsDirectory() {
		return importStage{}, errUnknownStage
	}
	ownerPath := filepath.Join(claim, stageOwner)
	info, err := os.Lstat(ownerPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(old.marker(key))) {
		return importStage{}, errUnknownStage
	}
	marker, err := os.ReadFile(ownerPath)
	if err != nil || !bytes.Equal(marker, old.marker(key)) {
		return importStage{}, errUnknownStage
	}
	entries, err := os.ReadDir(claim)
	if err != nil || len(entries) != 2 {
		return importStage{}, errUnknownStage
	}
	files, err := os.ReadDir(data)
	if err != nil {
		return importStage{}, err
	}
	for _, f := range files {
		switch f.Name() {
		case "candidate.sqlite3", "candidate.sqlite3-wal", "candidate.sqlite3-shm", "candidate.sqlite3-journal":
			if !f.Type().IsRegular() {
				return importStage{}, errUnknownStage
			}
		case "imported-audio":
			if !f.IsDir() {
				return importStage{}, errUnknownStage
			}
			contents, err := os.Open(filepath.Join(data, f.Name()))
			if err != nil {
				return importStage{}, err
			}
			for {
				entries, err := contents.ReadDir(128)
				for _, child := range entries {
					if !child.Type().IsRegular() {
						contents.Close()
						return importStage{}, errUnknownStage
					}
				}
				if err != nil {
					contents.Close()
					if !errors.Is(err, io.EOF) {
						return importStage{}, err
					}
					break
				}
			}
		default:
			return importStage{}, errUnknownStage
		}
	}
	for _, f := range files {
		if err = os.RemoveAll(filepath.Join(data, f.Name())); err != nil {
			return importStage{}, err
		}
	}
	accepted = true
	return importStage{path: data, cleanup: old.cleanup, reclaimed: true}, nil
}
