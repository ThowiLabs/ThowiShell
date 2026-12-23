package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// gpu_info: deteccion GPU/CUDA por todas las vias, best-effort. En
// Kaggle y contenedores la GPU puede existir pero nvidia-smi no estar
// en PATH, o faltar /dev/nvidia (GPU no pasada al contenedor): aqui se
// busca tambien en rutas conocidas y se devuelve que se encontro, que
// no, y pistas de por que podria no detectarse. Nunca falla.

var gpuEnvKeys = []string{
	"CUDA_VISIBLE_DEVICES", "NVIDIA_VISIBLE_DEVICES", "NVIDIA_DRIVER_CAPABILITIES",
	"CUDA_HOME", "CUDA_PATH", "CUDA_ROOT", "LD_LIBRARY_PATH", "LIBRARY_PATH",
	"ROCM_PATH", "HIP_VISIBLE_DEVICES", "ROCR_VISIBLE_DEVICES", "HSA_OVERRIDE_GFX_VERSION",
	"KAGGLE_KERNEL_RUN_TYPE", "KAGGLE_DATA_PROXY_TOKEN", "KAGGLE_URL_BASE",
	"TPU_NAME", "COLAB_GPU", "GOOGLE_CLOUD_PROJECT",
}

var isWindows = runtime.GOOS == "windows"

// gpuBinDirs: rutas conocidas donde suelen vivir nvidia-smi/nvcc
// aunque no esten en PATH, segun el sistema.
func gpuBinDirs() []string {
	if isWindows {
		sysRoot := os.Getenv("SystemRoot")
		if sysRoot == "" {
			sysRoot = `C:\Windows`
		}
		dirs := []string{
			filepath.Join(sysRoot, "System32"),
			`C:\Program Files\NVIDIA Corporation\NVSMI`,
		}
		if v := os.Getenv("CUDA_PATH"); v != "" {
			dirs = append(dirs, filepath.Join(v, "bin"))
		}
		if matches, _ := filepath.Glob(`C:\Program Files\NVIDIA GPU Computing Toolkit\CUDA\v*\bin`); len(matches) > 0 {
			dirs = append(dirs, matches...)
		}
		return dirs
	}
	dirs := []string{
		"/usr/local/cuda/bin", "/usr/local/nvidia/bin", "/opt/conda/bin",
		"/usr/lib/nvidia", "/opt/rocm/bin", "/usr/local/bin", "/usr/bin", "/bin",
	}
	if matches, _ := filepath.Glob("/usr/local/cuda-*/bin"); len(matches) > 0 {
		dirs = append(dirs, matches...)
	}
	return dirs
}

func findGPUCommand(name string) string {
	names := []string{name}
	if isWindows && !strings.HasSuffix(strings.ToLower(name), ".exe") {
		names = []string{name + ".exe", name}
	}
	for _, n := range names {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	// PATH del proceso puede venir recortado: buscar tambien en el
	// PATH original y en rutas conocidas de CUDA/conda/ROCm.
	dirs := filepath.SplitList(os.Getenv("PATH"))
	dirs = append(dirs, gpuBinDirs()...)
	for _, d := range dirs {
		if d == "" {
			continue
		}
		for _, n := range names {
			p := filepath.Join(d, n)
			// En Windows no hay bit de ejecucion: basta que exista.
			if info, err := os.Stat(p); err == nil && !info.IsDir() &&
				(isWindows || info.Mode()&0o111 != 0) {
				return p
			}
		}
	}
	return ""
}

func runShort(path string, timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	env := os.Environ()
	// Asegura que los comandos hijos encuentren sus librerias CUDA.
	sep := string(os.PathListSeparator)
	env = mergeEnv(env, []string{"PATH=" + strings.Join(append(filepath.SplitList(os.Getenv("PATH")), gpuBinDirs()...), sep)})
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if len(text) > 4000 {
		text = text[:4000] + "\n[truncado]"
	}
	if ctx.Err() == context.DeadlineExceeded {
		return text, fmt.Errorf("timeout %s", timeout)
	}
	return text, err
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return strings.TrimSpace(s)
}

// gpuInfoEntry: una GPU de nvidia-smi con todos sus datos.
type gpuInfoEntry struct {
	Indice    int     `json:"indice"`
	Nombre    string  `json:"nombre"`
	VRAMTotal string  `json:"vram_total,omitempty"`
	VRAMUsada string  `json:"vram_usada,omitempty"`
	UsoPct    float64 `json:"uso_pct"`
	Driver    string  `json:"driver,omitempty"`
	Compute   string  `json:"compute_cap,omitempty"`
}

// parseNvidiaSMIInfo: todas las filas de --query-gpu=
// index,name,memory.total,memory.used,utilization.gpu,driver_version,compute_cap
func parseNvidiaSMIInfo(out string) []gpuInfoEntry {
	var gpus []gpuInfoEntry
	for _, line := range strings.Split(out, "\n") {
		parts := strings.Split(line, ",")
		if len(parts) < 7 {
			continue
		}
		idx, err := strconv.Atoi(strings.TrimSpace(parts[0]))
		if err != nil {
			continue
		}
		uso, _ := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(parts[4]), "%")), 64)
		gpus = append(gpus, gpuInfoEntry{
			Indice: idx, Nombre: strings.TrimSpace(parts[1]),
			VRAMTotal: strings.TrimSpace(parts[2]), VRAMUsada: strings.TrimSpace(parts[3]),
			UsoPct: uso, Driver: strings.TrimSpace(parts[5]), Compute: strings.TrimSpace(parts[6]),
		})
	}
	return gpus
}

func toolGPUInfo() (string, bool) {
	report := map[string]any{}
	var pistas []string
	var modelos []string
	var gpus []gpuInfoEntry
	vram := ""
	driver := ""
	cudaToolkit := ""

	// --- entorno ---
	env := map[string]string{}
	for _, k := range gpuEnvKeys {
		if v, ok := os.LookupEnv(k); ok && v != "" {
			// No filtrar tokens de Kaggle: solo presencia.
			if strings.Contains(k, "TOKEN") {
				env[k] = "(presente)"
			} else {
				env[k] = v
			}
		}
	}
	var cudaPathEntries []string
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		if strings.Contains(strings.ToLower(d), "cuda") || strings.Contains(strings.ToLower(d), "nvidia") {
			cudaPathEntries = append(cudaPathEntries, d)
		}
	}
	if len(cudaPathEntries) > 0 {
		env["PATH_cuda"] = strings.Join(cudaPathEntries, string(os.PathListSeparator))
	}
	report["entorno"] = env
	if v := env["CUDA_VISIBLE_DEVICES"]; v == "-1" || strings.EqualFold(v, "NoDevFiles") {
		pistas = append(pistas, "CUDA_VISIBLE_DEVICES="+v+" oculta todas las GPU a CUDA")
	}
	if env["NVIDIA_VISIBLE_DEVICES"] == "none" || env["NVIDIA_VISIBLE_DEVICES"] == "void" {
		pistas = append(pistas, "NVIDIA_VISIBLE_DEVICES="+env["NVIDIA_VISIBLE_DEVICES"]+" : el contenedor no pide GPU al runtime NVIDIA")
	}

	// --- comandos ---
	type cmdInfo struct {
		Ruta   string `json:"ruta,omitempty"`
		Salida string `json:"salida,omitempty"`
		Error  string `json:"error,omitempty"`
	}
	comandos := map[string]cmdInfo{}
	probe := func(name string, timeout time.Duration, args ...string) (string, bool) {
		path := findGPUCommand(name)
		if path == "" {
			comandos[name] = cmdInfo{Error: "no encontrado en PATH ni en rutas conocidas"}
			return "", false
		}
		out, err := runShort(path, timeout, args...)
		ci := cmdInfo{Ruta: path, Salida: out}
		if err != nil {
			ci.Error = err.Error()
		}
		comandos[name] = ci
		if _, inPath := exec.LookPath(name); inPath != nil {
			pistas = append(pistas, name+" existe en "+path+" pero NO esta en PATH: los scripts que lo llaman por nombre fallaran")
		}
		return out, err == nil
	}

	if out, ok := probe("nvidia-smi", 5*time.Second,
		"--query-gpu=index,name,memory.total,memory.used,utilization.gpu,driver_version,compute_cap", "--format=csv,noheader"); ok && out != "" {
		gpus = parseNvidiaSMIInfo(out)
		for _, g := range gpus {
			modelos = append(modelos, g.Nombre)
			if vram == "" {
				vram = g.VRAMTotal
			}
			if driver == "" {
				driver = g.Driver
			}
		}
	} else if _, found := comandos["nvidia-smi"]; found && comandos["nvidia-smi"].Ruta != "" {
		pistas = append(pistas, "nvidia-smi existe pero no respondio: driver no cargado o GPU no pasada al contenedor/VM")
	}
	if out, ok := probe("nvcc", 5*time.Second, "--version"); ok {
		if m := regexp.MustCompile(`release ([0-9.]+)`).FindStringSubmatch(out); m != nil {
			cudaToolkit = m[1]
		}
	}
	if !isWindows {
		probe("nvidia-container-cli", 3*time.Second, "info")
		if out, ok := probe("rocm-smi", 5*time.Second, "--showproductname"); ok && out != "" {
			modelos = append(modelos, "ROCm: "+firstLine(out))
		}
		probe("rocminfo", 5*time.Second)
	}
	if out, ok := probe("vulkaninfo", 5*time.Second, "--summary"); ok {
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, "deviceName") {
				modelos = append(modelos, "Vulkan: "+strings.TrimSpace(strings.SplitN(line, "=", 2)[1]))
			}
		}
	}
	probe("clinfo", 5*time.Second)
	if isWindows && len(modelos) == 0 {
		// Sin nvidia-smi (GPU AMD/Intel o driver sin NVSMI): CIM
		// enumera las tarjetas que ve Windows.
		if ps := findGPUCommand("powershell"); ps != "" {
			out, err := runShort(ps, 15*time.Second, "-NoProfile", "-Command",
				"Get-CimInstance Win32_VideoController | Select-Object -ExpandProperty Name")
			comandos["Win32_VideoController"] = cmdInfo{Ruta: ps, Salida: out}
			if err == nil {
				for _, line := range strings.Split(out, "\n") {
					if line = strings.TrimSpace(line); line != "" {
						gpus = append(gpus, gpuInfoEntry{Indice: len(gpus), Nombre: line})
						modelos = append(modelos, line)
					}
				}
			}
		}
	}
	if out, ok := func() (string, bool) {
		if isWindows {
			return "", false
		}
		return probe("lspci", 3*time.Second)
	}(); ok && out != "" {
		var gpuLines []string
		for _, line := range strings.Split(out, "\n") {
			l := strings.ToLower(line)
			if strings.Contains(l, "vga") || strings.Contains(l, "3d controller") ||
				strings.Contains(l, "nvidia") || strings.Contains(l, "advanced micro devices") {
				gpuLines = append(gpuLines, strings.TrimSpace(line))
			}
		}
		ci := comandos["lspci"]
		ci.Salida = strings.Join(gpuLines, "\n")
		comandos["lspci"] = ci
		if len(gpuLines) > 0 && len(modelos) == 0 {
			pistas = append(pistas, "lspci ve hardware grafico pero nvidia-smi no: falta driver o paso de GPU al contenedor")
		}
	}
	if out, ok := func() (string, bool) {
		if isWindows {
			return "", false
		}
		return probe("lsmod", 3*time.Second)
	}(); ok {
		var mods []string
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, "nvidia") || strings.Contains(line, "amdgpu") || strings.Contains(line, "nouveau") {
				mods = append(mods, firstLine(line))
			}
		}
		ci := comandos["lsmod"]
		ci.Salida = strings.Join(mods, "\n")
		comandos["lsmod"] = ci
	}
	report["comandos"] = comandos

	// --- dispositivos ---
	dispositivos := []string{}
	devPatterns := []string{"/dev/nvidia*", "/dev/dri/*", "/dev/kfd"}
	if isWindows {
		devPatterns = nil // en Windows no hay /dev: manda nvidia-smi/CIM
	}
	for _, pattern := range devPatterns {
		matches, _ := filepath.Glob(pattern)
		dispositivos = append(dispositivos, matches...)
	}
	sort.Strings(dispositivos)
	report["dispositivos"] = dispositivos
	if data, err := os.ReadFile("/proc/driver/nvidia/version"); err == nil {
		report["driver_nvidia_proc"] = firstLine(string(data))
		if driver == "" {
			if m := regexp.MustCompile(`Kernel Module\s+([0-9.]+)`).FindStringSubmatch(string(data)); m != nil {
				driver = m[1]
			}
		}
	}
	hasNvidiaDev := false
	for _, d := range dispositivos {
		if strings.HasPrefix(d, "/dev/nvidia") {
			hasNvidiaDev = true
		}
	}
	if !hasNvidiaDev && !isWindows {
		pistas = append(pistas, "no hay /dev/nvidia*: si esto es un contenedor, la GPU no esta pasada (falta --gpus / runtime NVIDIA); en Kaggle, activa el acelerador GPU en los ajustes del notebook")
	}
	if isWindows && comandos["nvidia-smi"].Ruta == "" {
		pistas = append(pistas, "sin nvidia-smi.exe en PATH ni en System32/NVSMI: driver NVIDIA no instalado o GPU de otro fabricante (revisa Win32_VideoController)")
	}

	// --- librerias y toolkit ---
	librerias := []string{}
	if isWindows {
		sysRoot := os.Getenv("SystemRoot")
		if sysRoot == "" {
			sysRoot = `C:\Windows`
		}
		for _, pat := range []string{
			filepath.Join(sysRoot, "System32", "nvcuda.dll"),
			filepath.Join(sysRoot, "System32", "nvml.dll"),
		} {
			if _, err := os.Stat(pat); err == nil {
				librerias = append(librerias, pat)
			}
		}
		for _, d := range gpuBinDirs() {
			matches, _ := filepath.Glob(filepath.Join(d, "cudart64_*.dll"))
			librerias = append(librerias, matches...)
		}
	} else {
		libDirs := []string{"/usr/local/cuda/lib64", "/usr/local/nvidia/lib64", "/usr/lib/x86_64-linux-gnu",
			"/usr/lib64", "/opt/conda/lib", "/usr/local/lib"}
		if matches, _ := filepath.Glob("/usr/local/cuda-*/lib64"); len(matches) > 0 {
			libDirs = append(libDirs, matches...)
		}
		for _, d := range libDirs {
			for _, lib := range []string{"libcuda.so", "libcuda.so.1", "libcudart.so", "libcudart.so.*"} {
				matches, _ := filepath.Glob(filepath.Join(d, lib))
				librerias = append(librerias, matches...)
			}
		}
	}
	if path := findGPUCommand("ldconfig"); path != "" && !isWindows {
		if out, err := runShort(path, 5*time.Second, "-p"); err == nil {
			for _, line := range strings.Split(out, "\n") {
				if strings.Contains(line, "libcuda.so") || strings.Contains(line, "libcudart") {
					librerias = append(librerias, "ldconfig: "+strings.TrimSpace(line))
				}
			}
		}
	}
	sort.Strings(librerias)
	report["librerias"] = librerias
	hasLibcuda := false
	for _, l := range librerias {
		if strings.Contains(l, "libcuda.so") || strings.Contains(strings.ToLower(l), "nvcuda.dll") {
			hasLibcuda = true
		}
	}
	if !hasLibcuda {
		if isWindows {
			pistas = append(pistas, "no se encontro nvcuda.dll en System32: sin driver NVIDIA instalado, torch.cuda fallara aunque haya GPU fisica")
		} else {
			pistas = append(pistas, "no se encontro libcuda.so: sin driver NVIDIA instalado, torch.cuda fallara aunque haya GPU fisica")
		}
	}
	versionFiles := []string{"/usr/local/cuda/version.json", "/usr/local/cuda/version.txt"}
	if isWindows {
		versionFiles = nil
		if v := os.Getenv("CUDA_PATH"); v != "" {
			versionFiles = []string{filepath.Join(v, "version.json"), filepath.Join(v, "version.txt")}
		}
	}
	for _, f := range versionFiles {
		if data, err := os.ReadFile(f); err == nil {
			report["cuda_version_file"] = f + ": " + firstLine(string(data))
			if cudaToolkit == "" {
				if m := regexp.MustCompile(`([0-9]+\.[0-9]+)`).FindStringSubmatch(string(data)); m != nil {
					cudaToolkit = m[1]
				}
			}
			break
		}
	}
	if cudaToolkit == "" && env["CUDA_HOME"] == "" && env["CUDA_PATH"] == "" {
		pistas = append(pistas, "sin toolkit CUDA (nvcc, CUDA_PATH/CUDA_HOME): compilar extensiones CUDA fallara; torch con ruedas CUDA no lo necesita")
	}

	// --- Python / torch ---
	torch := map[string]any{"probado": false}
	py := ""
	pyCandidates := []string{"python3", "python"}
	if isWindows {
		pyCandidates = []string{"python", "py", "python3"}
	}
	for _, cand := range pyCandidates {
		if p := findGPUCommand(cand); p != "" {
			py = p
			break
		}
	}
	if py == "" {
		torch["error"] = "sin python en PATH ni rutas conocidas"
	} else {
		torch["python"] = py
		script := "import json\n" +
			"r={}\n" +
			"try:\n import torch\n r['torch']=torch.__version__\n r['cuda_disponible']=torch.cuda.is_available()\n" +
			" r['dispositivos']=torch.cuda.device_count()\n" +
			" r['nombres']=[torch.cuda.get_device_name(i) for i in range(torch.cuda.device_count())]\n" +
			" r['cuda_torch']=torch.version.cuda\n" +
			"except Exception as e:\n r['error']=type(e).__name__+': '+str(e)\n" +
			"print(json.dumps(r))"
		out, err := runShort(py, 20*time.Second, "-c", script)
		torch["probado"] = true
		var parsed map[string]any
		if jerr := json.Unmarshal([]byte(firstLine(out)), &parsed); jerr == nil {
			for k, v := range parsed {
				torch[k] = v
			}
		} else {
			torch["salida"] = out
			if err != nil {
				torch["error"] = err.Error()
			}
		}
		if disp, _ := torch["cuda_disponible"].(bool); disp {
			if nombres, ok := torch["nombres"].([]any); ok {
				for _, n := range nombres {
					if s, ok := n.(string); ok && s != "" {
						found := false
						for _, m := range modelos {
							if m == s {
								found = true
							}
						}
						if !found {
							modelos = append(modelos, s)
						}
					}
				}
			}
		} else if _, hasTorch := torch["torch"]; hasTorch {
			pistas = append(pistas, "torch esta instalado pero cuda.is_available() es False: revisa CUDA_VISIBLE_DEVICES, el driver y que la rueda de torch sea con CUDA (torch.version.cuda)")
		}
	}
	report["python_torch"] = torch

	detectada := len(modelos) > 0 || hasNvidiaDev
	if disp, _ := torch["cuda_disponible"].(bool); disp {
		detectada = true
	}
	report["gpu_detectada"] = detectada
	report["modelos"] = modelos
	if len(gpus) > 0 {
		report["gpus"] = gpus
		report["gpu_total"] = len(gpus)
		totalMiB := 0
		for _, g := range gpus {
			if f := strings.Fields(g.VRAMTotal); len(f) > 0 {
				if n, err := strconv.Atoi(f[0]); err == nil {
					totalMiB += n
				}
			}
		}
		if totalMiB > 0 {
			report["vram_total_mib"] = totalMiB
		}
	}
	if vram != "" {
		report["vram"] = vram
		if n, err := strconv.Atoi(strings.Fields(vram)[0]); err == nil {
			report["vram_mib"] = n
		}
	}
	if driver != "" {
		report["driver"] = driver
	}
	if cudaToolkit != "" {
		report["cuda_toolkit"] = cudaToolkit
	}
	if !detectada && len(pistas) == 0 {
		pistas = append(pistas, "sin senales de GPU: probablemente esta maquina/contenedor no tiene GPU asignada")
	}
	report["pistas"] = pistas

	out, _ := json.MarshalIndent(report, "", "  ")
	return string(out), false
}
