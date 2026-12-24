package main

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func binaryName() string { return "thowishell" }

func maybeRunAsService(args []string) (bool, error) { return false, nil }

// detectManager elige el gestor de servicios presente en el host.
func detectManager(prefix string) string {
	has := func(p string) bool {
		_, err := os.Stat(filepath.Join(prefix, p))
		return err == nil
	}
	inPath := func(name string) bool {
		_, err := exec.LookPath(name)
		return err == nil
	}
	switch {
	case has("/run/systemd/system") || inPath("systemctl") && has("/etc/systemd/system"):
		return "systemd"
	case inPath("rc-update") && has("/etc/init.d"):
		return "openrc"
	case has("/etc/sv") && inPath("sv"):
		return "runit"
	case has("/etc/init.d") && (inPath("update-rc.d") || inPath("chkconfig")):
		return "sysv"
	}
	return "none"
}

func runInstallCommand(args []string) error {
	opts, err := parseInstallArgs(args)
	if err != nil {
		return err
	}
	exe, _ := os.Executable()
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	manager := opts.Manager
	if manager == "" {
		manager = detectManager(opts.Prefix)
	}
	in := &installer{
		opts:    opts,
		manager: manager,
		exePath: exe,
		out:     os.Stdout,
		in:      os.Stdin,
	}
	real := opts.Prefix == ""
	if opts.DryRun {
		in.printPlan()
		fmt.Println("(dry-run: no se toco nada)")
		return nil
	}
	if real && os.Geteuid() != 0 {
		return fmt.Errorf("instalar/eliminar el servicio requiere root: usa sudo %s %s",
			filepath.Base(exe), strings.Join(args, " "))
	}
	if real {
		in.runCmd = func(name string, a ...string) error {
			cmd := exec.Command(name, a...)
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			return cmd.Run()
		}
		in.ensureUser = ensureServiceUser
		in.removeUser = removeServiceUser
		in.chown = chownToServiceUser
		in.chownBase = chownToRoot
		in.healthOK = func(port int) bool {
			client := &http.Client{Timeout: time.Second}
			for i := 0; i < 10; i++ {
				resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/login", port))
				if err == nil {
					resp.Body.Close()
					if resp.StatusCode == http.StatusOK {
						return true
					}
				}
				time.Sleep(500 * time.Millisecond)
			}
			return false
		}
	}
	if opts.Install {
		return in.doInstall()
	}
	return in.doRemove()
}

func ensureServiceUser() error {
	if _, err := user.Lookup(serviceUser); err == nil {
		return nil
	}
	nologin := "/usr/sbin/nologin"
	if _, err := os.Stat(nologin); err != nil {
		nologin = "/sbin/nologin"
	}
	// Debian/Ubuntu y similares.
	if path, err := exec.LookPath("useradd"); err == nil {
		cmd := exec.Command(path, "--system", "--no-create-home",
			"--home-dir", installBaseDir, "--shell", nologin, serviceUser)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		return cmd.Run()
	}
	// Alpine/BusyBox.
	if path, err := exec.LookPath("adduser"); err == nil {
		cmd := exec.Command(path, "-S", "-D", "-H", "-h", installBaseDir,
			"-s", nologin, serviceUser)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		return cmd.Run()
	}
	return fmt.Errorf("no hay useradd ni adduser para crear %s", serviceUser)
}

func removeServiceUser() error {
	if path, err := exec.LookPath("userdel"); err == nil {
		return exec.Command(path, serviceUser).Run()
	}
	if path, err := exec.LookPath("deluser"); err == nil {
		return exec.Command(path, serviceUser).Run()
	}
	return nil
}

func chownToServiceUser(path string) error {
	u, err := user.Lookup(serviceUser)
	if err != nil {
		return err
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	return os.Lchown(path, uid, gid) // nunca seguir symlinks (TS-21)
}

// chownToRoot: base y binario de root; el servicio solo lee/ejecuta
// y no puede sustituir el binario ni plantar symlinks en la base.
func chownToRoot(path string) error {
	if err := os.Lchown(path, 0, 0); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return os.Chmod(path, 0o755)
	}
	return os.Chmod(path, 0o755)
}
