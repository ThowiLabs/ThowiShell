//go:build !linux

package main

import "errors"

func mkfifo(path string) error { return errors.New("sin fifo") }
