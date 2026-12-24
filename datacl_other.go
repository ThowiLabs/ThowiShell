//go:build !linux && !windows

package main

func restrictDataACL(path string) {}
