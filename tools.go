package main

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// grep, glob, webfetch y system_info. El resto de archivos va en
// files.go. Todo como root, sin scopes.

var skipDirs = map[string]bool{".git": true, "node_modules": true}

func isBinary(data []byte) bool {
	if len(data) > 8192 {
		data = data[:8192]
	}
	for _, b := range data {
		if b == 0 {
			return true
		}
	}
	return !utf8.Valid(data)
}

// Presupuestos de grep/glob (TS-16): sin ellos un arbol enorme o un
// FIFO cuelgan la herramienta y agotan RAM/CPU.
const (
	grepMaxFiles   = 10000
	grepMaxBytes   = 64 << 20
	grepMaxFile    = 5 << 20
	scanMaxVisited = 50000
	scanDeadline   = 10 * time.Second
)

func toolGrep(raw json.RawMessage) (string, bool) {
	var args struct {
		Pattern    string `json:"pattern"`
		Path       string `json:"path"`
		Literal    bool   `json:"literal"`
		MaxResults int    `json:"max_results"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.Pattern == "" {
		return "pattern es obligatorio", true
	}
	if len(args.Pattern) > 4096 {
		return "pattern demasiado largo (max 4096)", true
	}
	pattern := args.Pattern
	if args.Literal {
		pattern = regexp.QuoteMeta(pattern)
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "regex invalida: " + err.Error(), true
	}
	root := args.Path
	if root == "" {
		root = "."
	}
	max := args.MaxResults
	if max <= 0 {
		max = 100
	}
	if max > 500 {
		max = 500
	}
	var out []string
	files, bytesRead := 0, int64(0)
	deadline := time.Now().Add(scanDeadline)
	truncatedScan := false
	scan := func(path string) {
		if len(out) >= max || truncatedScan {
			return
		}
		if files >= grepMaxFiles || bytesRead >= grepMaxBytes || time.Now().After(deadline) {
			truncatedScan = true
			return
		}
		data, err := readRegularLimited(path, grepMaxFile)
		if err != nil || isBinary(data) {
			return
		}
		files++
		bytesRead += int64(len(data))
		for i, line := range strings.Split(string(data), "\n") {
			if re.MatchString(line) {
				text := strings.TrimSpace(line)
				if len(text) > 300 {
					text = text[:300]
				}
				out = append(out, fmt.Sprintf("%s:%d:%s", path, i+1, text))
				if len(out) >= max {
					return
				}
			}
		}
	}
	info, err := os.Stat(root)
	if err != nil {
		return err.Error(), true
	}
	if !info.IsDir() {
		scan(root)
	} else {
		visited := 0
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			visited++
			if visited > scanMaxVisited || truncatedScan {
				truncatedScan = true
				return filepath.SkipAll
			}
			if d.IsDir() {
				if skipDirs[d.Name()] && path != root {
					return filepath.SkipDir
				}
				return nil
			}
			// Solo regulares reales: symlinks/FIFO/dispositivos se
			// saltan (un symlink a /dev/zero no debe leerse).
			if !d.Type().IsRegular() {
				return nil
			}
			scan(path)
			if len(out) >= max {
				return filepath.SkipAll
			}
			return nil
		})
	}
	if len(out) == 0 {
		if truncatedScan {
			return "sin coincidencias en la parte escaneada (presupuesto de escaneo agotado)", false
		}
		return "sin coincidencias", false
	}
	result := capOutput(strings.Join(out, "\n"))
	if truncatedScan {
		result += "\n[escaneo truncado por presupuesto]"
	}
	return result, false
}

// matchGlob casa segmentos con filepath.Match y ** para cero o mas
// directorios (ej. **/*.go, src/**/*.ts).
func matchGlob(pattern, path string) bool {
	p := strings.Split(filepath.ToSlash(pattern), "/")
	s := strings.Split(filepath.ToSlash(path), "/")
	if len(p) > 64 || len(s) > 256 {
		return false
	}
	// Memo: sin el, patrones con varios ** son exponenciales.
	memo := map[[2]int]bool{}
	var rec func(pi, si int) bool
	rec = func(pi, si int) (result bool) {
		key := [2]int{pi, si}
		if v, ok := memo[key]; ok {
			return v
		}
		defer func() { memo[key] = result }()
		for pi < len(p) {
			if p[pi] == "**" {
				if pi == len(p)-1 {
					return true
				}
				for k := si; k <= len(s); k++ {
					if rec(pi+1, k) {
						return true
					}
				}
				return false
			}
			if si >= len(s) {
				return false
			}
			ok, err := filepath.Match(p[pi], s[si])
			if err != nil || !ok {
				return false
			}
			pi++
			si++
		}
		return si == len(s)
	}
	return rec(0, 0)
}

func toolGlob(raw json.RawMessage) (string, bool) {
	var args struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.Pattern == "" {
		return "pattern es obligatorio", true
	}
	root := args.Path
	if root == "" {
		root = "."
	}
	if len(args.Pattern) > 4096 {
		return "pattern demasiado largo (max 4096)", true
	}
	var out []string
	visited := 0
	deadline := time.Now().Add(scanDeadline)
	truncatedScan := false
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		visited++
		if visited > scanMaxVisited || time.Now().After(deadline) {
			truncatedScan = true
			return filepath.SkipAll
		}
		if d.IsDir() {
			if skipDirs[d.Name()] && path != root {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			rel = path
		}
		if matchGlob(args.Pattern, rel) || matchGlob(args.Pattern, path) {
			out = append(out, path)
			if len(out) >= 500 {
				return filepath.SkipAll
			}
		}
		return nil
	})
	if err != nil {
		return err.Error(), true
	}
	sort.Strings(out)
	if len(out) == 0 {
		if truncatedScan {
			return "sin coincidencias en la parte escaneada (presupuesto de escaneo agotado)", false
		}
		return "sin coincidencias", false
	}
	result := capOutput(strings.Join(out, "\n"))
	if truncatedScan {
		result += "\n[escaneo truncado por presupuesto]"
	}
	return result, false
}

var (
	scriptStyleRe = regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>`)
	tagRe         = regexp.MustCompile(`(?s)<[^>]+>`)
	blankLinesRe  = regexp.MustCompile(`\n{3,}`)
)

// --- webfetch con proteccion SSRF (TS-15) ---
//
// Por defecto solo se marca a IPs publicas: el dialer resuelve el
// host, descarta toda IP no publica y marca la IP comprobada (sin
// ventana DNS-rebinding entre comprobacion y conexion). Cada
// redirect vuelve a pasar por el mismo dialer. Para fetchear la
// LAN/localhost a proposito: WEBFETCH_ALLOW_INTERNAL=1 en .env
// (opt-in documentado en README; un agente inducido podria usarlo
// contra servicios internos, por eso viene apagado).

var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),   // CGNAT
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF special
	netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2
	netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3
	netip.MustParsePrefix("240.0.0.0/4"),     // reservado
	netip.MustParsePrefix("64:ff9b::/96"),    // NAT64 (embebe IPv4)
	netip.MustParsePrefix("2001:db8::/32"),   // documentacion
	netip.MustParsePrefix("2002::/16"),       // 6to4 (embebe IPv4)
}

func isPublicWebfetchIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || !ip.IsGlobalUnicast() {
		return false
	}
	for _, p := range nonPublicPrefixes {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// publicDialContext marca solo IPs publicas del host pedido.
func publicDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	var ips []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{ip}
	} else {
		addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		for _, a := range addrs {
			if ip, ok := netip.AddrFromSlice(a.IP); ok {
				ips = append(ips, ip)
			}
		}
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	var lastErr error
	tried := 0
	for _, ip := range ips {
		if !isPublicWebfetchIP(ip) {
			continue
		}
		tried++
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if tried == 0 {
		return nil, fmt.Errorf("webfetch: %s no resuelve a una IP publica (SSRF bloqueado; WEBFETCH_ALLOW_INTERNAL=1 para permitir internas)", host)
	}
	return nil, lastErr
}

func webfetchClient(allowInternal bool) *http.Client {
	transport := &http.Transport{
		Proxy:                 nil, // un proxy del entorno saltaria el dialer
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          4,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
	}
	if !allowInternal {
		transport.DialContext = publicDialContext
	} else {
		transport.DialContext = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
	}
	return &http.Client{
		Timeout:   15 * time.Second,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("webfetch: demasiados redirects")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("webfetch: redirect a esquema no permitido %q", req.URL.Scheme)
			}
			if req.URL.Host == "" || req.URL.User != nil {
				return fmt.Errorf("webfetch: redirect invalido")
			}
			// La IP del nuevo destino la revalida el dialer al marcar.
			return nil
		},
	}
}

func (a *app) toolWebfetch(raw json.RawMessage) (string, bool) {
	var args struct {
		URL      string `json:"url"`
		Format   string `json:"format"`
		MaxBytes int    `json:"max_bytes"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.URL == "" {
		return "url es obligatoria", true
	}
	u, err := url.Parse(args.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "url debe ser http o https", true
	}
	if u.User != nil {
		return "url con credenciales no permitida", true
	}
	max := args.MaxBytes
	if max <= 0 || max > 200<<10 {
		max = 200 << 10
	}
	format := args.Format
	if format == "" {
		format = "markdown"
	}
	if format != "markdown" && format != "text" && format != "html" {
		return "format debe ser markdown, text o html", true
	}
	req, err := http.NewRequest(http.MethodGet, args.URL, nil)
	if err != nil {
		return err.Error(), true
	}
	req.Header.Set("User-Agent", "ThowiShell/"+version)
	resp, err := webfetchClient(a.cfg.WebfetchAllowInternal).Do(req)
	if err != nil {
		return err.Error(), true
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(max)+1))
	if err != nil {
		return err.Error(), true
	}
	text := string(body)
	truncated := len(body) > max
	if truncated {
		text = text[:max]
	}
	if format != "html" && strings.Contains(resp.Header.Get("Content-Type"), "html") {
		text = scriptStyleRe.ReplaceAllString(text, " ")
		if format == "markdown" {
			text = htmlToMarkdown(text)
		}
		text = tagRe.ReplaceAllString(text, "\n")
		text = html.UnescapeString(text)
		lines := []string{}
		for _, line := range strings.Split(text, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				lines = append(lines, line)
			}
		}
		text = blankLinesRe.ReplaceAllString(strings.Join(lines, "\n"), "\n\n")
	}
	head := fmt.Sprintf("HTTP %d %s\n\n", resp.StatusCode, resp.Header.Get("Content-Type"))
	if truncated {
		text += "\n[truncado]"
	}
	return head + text, resp.StatusCode >= 400
}

func (a *app) toolSystemInfo() (string, bool) {
	host, _ := os.Hostname()
	var b strings.Builder
	cores := float64(runtime.NumCPU())
	if a.metrics != nil {
		if m, ok := a.metrics.latest(); ok && m.Cores > 0 {
			cores = m.Cores
		}
	}
	fmt.Fprintf(&b, "thowishell: %s\nhostname: %s\nso: %s/%s\ncpu: %g\ncpu_host: %d\n", displayVersion(), host, runtime.GOOS, runtime.GOARCH, cores, runtime.NumCPU())
	for _, line := range systemStats() {
		b.WriteString(line + "\n")
	}
	for _, line := range a.metricsLines() {
		b.WriteString(line + "\n")
	}
	info := elevationInfo()
	fmt.Fprintf(&b, "elevado: %v (puede_elevar: %v, metodo: %s)\n", info.YaElevado, info.PuedeElevar, info.Metodo)
	return b.String(), false
}

var (
	mdHeadingRe = regexp.MustCompile(`(?is)<h([1-6])[^>]*>(.*?)</h[1-6]>`)
	mdLinkRe    = regexp.MustCompile(`(?is)<a\s+[^>]*href="([^"]+)"[^>]*>(.*?)</a>`)
	mdStrongRe  = regexp.MustCompile(`(?is)<(strong|b)>(.*?)</(strong|b)>`)
	mdEmRe      = regexp.MustCompile(`(?is)<(em|i)>(.*?)</(em|i)>`)
	mdCodeRe    = regexp.MustCompile(`(?is)<code>(.*?)</code>`)
	mdLiRe      = regexp.MustCompile(`(?is)<li[^>]*>`)
	mdBlockRe   = regexp.MustCompile(`(?is)</(p|div|section|article|tr|ul|ol|blockquote)>|<br\s*/?>`)
)

// htmlToMarkdown: conversion basica (titulos, enlaces, enfasis, listas)
// antes de quitar el resto de etiquetas.
func htmlToMarkdown(s string) string {
	s = mdHeadingRe.ReplaceAllStringFunc(s, func(m string) string {
		parts := mdHeadingRe.FindStringSubmatch(m)
		n, _ := strconv.Atoi(parts[1])
		return "\n" + strings.Repeat("#", n) + " " + tagRe.ReplaceAllString(parts[2], "") + "\n"
	})
	s = mdLinkRe.ReplaceAllStringFunc(s, func(m string) string {
		parts := mdLinkRe.FindStringSubmatch(m)
		text := strings.TrimSpace(tagRe.ReplaceAllString(parts[2], ""))
		if text == "" {
			text = parts[1]
		}
		return "[" + text + "](" + parts[1] + ")"
	})
	s = mdStrongRe.ReplaceAllString(s, "**$2**")
	s = mdEmRe.ReplaceAllString(s, "*$2*")
	s = mdCodeRe.ReplaceAllString(s, "`$1`")
	s = mdLiRe.ReplaceAllString(s, "\n- ")
	s = mdBlockRe.ReplaceAllString(s, "\n")
	return s
}
