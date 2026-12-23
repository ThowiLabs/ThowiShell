//go:build !linux && !windows

package main

import (
	"context"
	"fmt"
	"runtime"
)

func elevationInfo() elevatedInfo {
	return elevatedInfo{SO: runtime.GOOS, Metodo: "ninguno",
		Detalle: "permisos elevados no implementados en " + runtime.GOOS}
}

func platformElevatedRun(ctx context.Context, spec shellSpec, command, cwd string, env, envNames []string, sudoPass string) ([]byte, int, error) {
	return nil, -1, fmt.Errorf("no se puede elevar: no implementado en %s", runtime.GOOS)
}
