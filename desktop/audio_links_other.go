//go:build !darwin

package main

import "os"

func canRepairAudio(info os.FileInfo) bool { return info.Mode().IsRegular() }
