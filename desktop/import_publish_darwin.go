package main

import "golang.org/x/sys/unix"

func publishNewPath(staging, dest string) error {
	return unix.RenameatxNp(unix.AT_FDCWD, staging, unix.AT_FDCWD, dest, unix.RENAME_EXCL)
}
