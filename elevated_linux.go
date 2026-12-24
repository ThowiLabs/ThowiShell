//go:build linux

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

func sudoPath() string {
	p, err := exec.LookPath("sudo")
	if err != nil {
		return ""
	}
	return p
}

func sudoSinPassword(sudo string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, sudo, "-n", "true")
	cmd.Env = baseEnv(false)
	return cmd.Run() == nil
}

func elevationInfo() elevatedInfo {
	info := elevatedInfo{SO: "linux", Metodo: "ninguno"}
	if os.Geteuid() == 0 {
		info.YaElevado, info.PuedeElevar, info.Metodo = true, true, "root"
		info.Detalle = "el proceso ya corre como root: elevated:true ejecuta directo"
		return info
	}
	sudo := sudoPath()
	info.SudoDisponible = sudo != ""
	if sudo == "" {
		info.Detalle = "no hay sudo en esta maquina y el proceso no es root: no se puede elevar"
		return info
	}
	info.PuedeElevar = true
	if sudoSinPassword(sudo) {
		info.SudoSinPassword, info.Metodo = true, "sudo-sin-password"
		info.Detalle = "sudo no pide contrasena: elevated:true usa sudo -n"
	} else {
		info.Metodo = "sudo-con-secreto"
		info.Detalle = "sudo pide contrasena: pide al usuario un secreto con secret_request (temporal) y pasa su nombre en sudo_secret; nunca veras la contrasena"
	}
	return info
}

// sudoArgs construye la invocacion sudo sin que la contrasena
// pueda quedar en stdin del comando (TS-18):
//   - si sudo no pide contrasena (cache/NOPASSWD), -n y sin stdin,
//     aunque venga sudo_secret;
//   - si la pide, -S lee una linea, y el comando se envuelve en
//     sh con stdin a /dev/null: aunque sudo no la consumiera (la
//     cache se activo entre la comprobacion y el arranque), el
//     comando nunca la ve.
func sudoArgs(sudo string, spec shellSpec, command string, envNames []string, sudoPass string) (args []string, stdin string) {
	if len(envNames) > 0 {
		args = append(args, "--preserve-env="+strings.Join(envNames, ","))
	}
	if sudoPass != "" && !sudoSinPassword(sudo) {
		args = append(args, "-S", "-p", "")
		stdin = sudoPass + "\n"
		sh := "/bin/sh"
		if _, err := os.Stat(sh); err != nil {
			sh = "/usr/bin/sh"
		}
		args = append(args, "--", sh, "-c", `exec </dev/null; exec "$@"`, "thowishell-sudo", spec.Path)
		args = append(args, spec.oneShotArgs(command)...)
		return args, stdin
	}
	args = append(args, "-n", "--", spec.Path)
	args = append(args, spec.oneShotArgs(command)...)
	return args, ""
}

func platformElevatedRun(ctx context.Context, spec shellSpec, command, cwd string, env, envNames []string, sudoPass string) ([]byte, int, error) {
	if os.Geteuid() == 0 {
		return runShellCommand(ctx, spec, command, cwd, env, envNames, false, "")
	}
	sudo := sudoPath()
	if sudo == "" {
		return nil, -1, fmt.Errorf("no se puede elevar: el proceso no es root y no hay sudo en esta maquina")
	}
	args, stdin := sudoArgs(sudo, spec, command, envNames, sudoPass)
	cmd := exec.CommandContext(ctx, sudo, args...)
	setProcessGroup(cmd)
	cmd.Cancel = func() error { return killProcessTree(cmd) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Env = env
	if cwd != "" {
		cmd.Dir = cwd
	}
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			if sudoPass == "" && strings.Contains(string(out), "password is required") {
				return out, ee.ExitCode(), fmt.Errorf("sudo pide contrasena: pide un secreto con secret_request y pasa sudo_secret con su nombre")
			}
			return out, ee.ExitCode(), nil
		}
		return out, -1, err
	}
	return out, 0, nil
}
