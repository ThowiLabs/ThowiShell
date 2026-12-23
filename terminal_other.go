//go:build !linux

package main

import (
	"errors"
	"os"
	"syscall"
)

func openPTY() (*os.File, *os.File, error) {
	return nil, nil, errors.New("terminal: solo Linux")
}

func setWinsize(f *os.File, cols, rows int) error { return nil }

func sysprocAttr() *syscall.SysProcAttr { return nil }
