package main

import (
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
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
	scan := func(path string) {
		if len(out) >= max {
			return
		}
		data, err := os.ReadFile(path)
		if err != nil || len(data) > 5<<20 || isBinary(data) {
			return
		}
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
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if skipDirs[d.Name()] && path != root {
					return filepath.SkipDir
				}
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
		return "sin coincidencias", false
	}
	return capOutput(strings.Join(out, "\n")), false
}

// matchGlob casa segmentos con filepath.Match y ** para cero o mas
// directorios (ej. **/*.go, src/**/*.ts).
func matchGlob(pattern, path string) bool {
	p := strings.Split(filepath.ToSlash(pattern), "/")
	s := strings.Split(filepath.ToSlash(path), "/")
	var rec func(pi, si int) bool
	rec = func(pi, si int) bool {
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
	var out []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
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
		return "sin coincidencias", false
	}
	return capOutput(strings.Join(out, "\n")), false
}

var (
	scriptStyleRe = regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>`)
	tagRe         = regexp.MustCompile(`(?s)<[^>]+>`)
	blankLinesRe  = regexp.MustCompile(`\n{3,}`)
)

func toolWebfetch(raw json.RawMessage) (string, bool) {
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
	max := args.MaxBytes
	if max <= 0 || max > 200<<10 {
		max = 200 << 10
	}
	req, err := http.NewRequest(http.MethodGet, args.URL, nil)
	if err != nil {
		return err.Error(), true
	}
	req.Header.Set("User-Agent", "ThowiShell/0.1")
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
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
	format := args.Format
	if format == "" {
		format = "markdown"
	}
	if format != "markdown" && format != "text" && format != "html" {
		return "format debe ser markdown, text o html", true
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

func procValue(file, key string) string {
	data, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, key) {
			return strings.TrimSpace(strings.TrimPrefix(line, key))
		}
	}
	return ""
}

func toolSystemInfo() (string, bool) {
	host, _ := os.Hostname()
	var b strings.Builder
	fmt.Fprintf(&b, "hostname: %s\nso: %s/%s\ncpu: %d\n", host, runtime.GOOS, runtime.GOARCH, runtime.NumCPU())
	if v := procValue("/proc/meminfo", "MemTotal:"); v != "" {
		fmt.Fprintf(&b, "ram_total: %s\n", v)
	}
	if v := procValue("/proc/meminfo", "MemAvailable:"); v != "" {
		fmt.Fprintf(&b, "ram_disponible: %s\n", v)
	}
	if data, err := os.ReadFile("/proc/uptime"); err == nil {
		if secs, err := strconv.ParseFloat(strings.Fields(string(data))[0], 64); err == nil {
			fmt.Fprintf(&b, "uptime: %s\n", (time.Duration(secs) * time.Second).Round(time.Minute))
		}
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err == nil {
		total := st.Blocks * uint64(st.Bsize)
		free := st.Bavail * uint64(st.Bsize)
		fmt.Fprintf(&b, "disco_raiz_total_gb: %.1f\ndisco_raiz_libre_gb: %.1f\n",
			float64(total)/1e9, float64(free)/1e9)
	}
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
