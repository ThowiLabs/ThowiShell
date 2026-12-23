//go:build !linux && !windows

package main

import "os/exec"

// Otros sistemas: sin PTY no hay ayudante util; estas funciones solo
// existen para que el binario compile igual.
func detachHelper(cmd *exec.Cmd) {}

func ignoreHangup() {}

func foregroundInfo(proc ptyProc) (string, bool, string) { return "", false, "" }
