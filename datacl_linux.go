//go:build linux

package main

// En Linux mandan los permisos 0700/0600 ya forzados.
func restrictDataACL(path string) {}
