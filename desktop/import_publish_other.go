//go:build !darwin

package main

import "os"

func publishNewPath(staging, dest string) error { return os.Rename(staging, dest) }

func beginImportStage(parent, dest string) (importStage, error) {
	tmp, err := os.MkdirTemp(parent, ".v3-import-")
	if err != nil {
		return importStage{}, err
	}
	return importStage{path: tmp, cleanup: func(published bool) error {
		if published {
			return nil
		}
		return os.RemoveAll(tmp)
	}}, nil
}
