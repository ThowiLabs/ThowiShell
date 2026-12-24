//go:build !linux && !windows

package main

import "os"

func fileIdentity(f *os.File) string { return "" }
