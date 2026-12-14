//go:build windows || linux

package main

// #include <stdlib.h>
import "C"
import "unsafe"

func freeDeviceID(p unsafe.Pointer) { C.free(p) }
