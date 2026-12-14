package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

var errExportChanged = errors.New("export_target_changed")
var errExportTarget = errors.New("invalid_export_target")

// Stage in the destination directory. New files publish exclusively; replacing
// an existing regular file requires the reviewed inode, size and modification.
func publishExportFile(ctx context.Context, path, prefix string, source, confirmed os.FileInfo, write func(*os.File) error) error {
	check := func() error {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			if confirmed != nil {
				return errExportChanged
			}
			return nil
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || (source != nil && os.SameFile(info, source)) {
			return errExportTarget
		}
		if confirmed == nil {
			return os.ErrExist
		}
		if !os.SameFile(info, confirmed) || info.Size() != confirmed.Size() || !info.ModTime().Equal(confirmed.ModTime()) {
			return errExportChanged
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), prefix)
	if err != nil {
		return err
	}
	published := false
	defer func() {
		if !published {
			os.Remove(temp.Name())
		}
	}()
	err = write(temp)
	if err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if confirmed == nil {
		err = publishNewPath(temp.Name(), path)
		published = err == nil
		return err
	}
	// Serialize approved replacements from concurrent exporters. The open
	// inode must still be the one reviewed, including after acquiring its lock.
	handle, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer handle.Close()
	if err = unix.Flock(int(handle.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return err
	}
	current, err := handle.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(current, confirmed) {
		return errExportChanged
	}
	if err = check(); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	err = os.Rename(temp.Name(), path)
	published = err == nil
	return err
}
