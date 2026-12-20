// shift_sync.go 自动采集 Shift 客户端指纹：本地安装包 + 源码仓库。
//
// 目标：Shift 升级（UA 里的 Chrome 版本、应用版本、rustls 版本变化）后，网关不需要
// 人工重新抓包/改常量就能跟上对齐档案。
//
// 数据来源与优先级：
//  1. 本地已安装的 Shift 可执行文件（macOS .app / Windows 安装目录）——提取其中所有
//     浏览器形态 UA 与版本；这是「这台机器上实际运行的 Shift」。
//  2. Shift 源码仓库（默认 GitHub raw main，可配镜像）——提取权威常量
//     DEFAULT_HTTP_USER_AGENT、workspace 版本、Cargo.lock 里的 rustls/ring 版本。
//     源码 UA 若能在本地二进制里找到，说明本地与源码一致，直接用源码常量；
//     若本地二进制里没有（本地版本较旧或源码已 ahead），沿用本地二进制里提取的 UA
//     并记录警告。没有本地安装（网关跑在服务器）时直接用源码常量。
//  3. 同步失败时不降级：保留上一次成功档案，只追加警告。
//
// TLS：按 Cargo.lock 的 rustls/ring 版本判断是否仍落在已取证档位（0.23.x + ring 0.17.x，
// 真机抓包 JA4=t13d0b0aht_61a7ad8aa9b6_867a6ff6dde3）。大版本变化时仍沿用旧档位以避免
// 退回明显不同的 Node 指纹，但置 TLSVerified=false 并在面板/日志给出警告。
package upstream

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultShiftSyncBaseURL Shift 源码默认 raw 根地址（main 分支）。
	DefaultShiftSyncBaseURL = "https://raw.githubusercontent.com/magicapple123/workbuddy-shift/main"
	maxShiftSyncBody        = 4 << 20
)

var (
	shiftBinaryUAre  = regexp.MustCompile(shiftBrowserUABody)
	shiftChromeVerRe = regexp.MustCompile(`Chrome/([0-9]+)`)
)

// shiftBinaryNames 可执行文件候选名（小写比较），同时用于目录探测与显式路径目录内查找。
var shiftBinaryNames = map[string]bool{
	"workbuddy-shift-desktop":     true,
	"workbuddy-shift-desktop.exe": true,
	"workbuddy shift.exe":         true,
	"workbuddy-shift.exe":         true,
	"workbuddy-shift":             true,
}

// ShiftSyncOptions 控制一次同步。
type ShiftSyncOptions struct {
	// AppPath 显式 Shift 安装目录或可执行文件；空则按平台默认位置探测。
	AppPath string
	// BaseURL 源码仓库 raw 根地址；空用 DefaultShiftSyncBaseURL。
	BaseURL string
	// Client 可注入的 HTTP 客户端（测试用）；空用 8 秒超时的默认客户端。
	Client *http.Client
	// GOOS / Env / HomeDir 可注入的平台参数（测试用）；空取运行时值。
	GOOS    string
	Env     func(string) string
	HomeDir string
}

// ShiftLocalSnapshot 本地安装扫描结果。
type ShiftLocalSnapshot struct {
	Found   bool      `json:"found"`
	Path    string    `json:"path,omitempty"`
	Version string    `json:"version,omitempty"`
	UAs     []string  `json:"uas,omitempty"`
	Size    int64     `json:"size,omitempty"`
	ModTime time.Time `json:"-"`
}

// ShiftRepoSyncSnapshot 源码仓库快照。
type ShiftRepoSyncSnapshot struct {
	BaseURL       string `json:"base_url"`
	Version       string `json:"version,omitempty"`
	UA            string `json:"ua,omitempty"`
	RustlsVersion string `json:"rustls_version,omitempty"`
	RingVersion   string `json:"ring_version,omitempty"`
	Digest        string `json:"digest,omitempty"`
}

// ShiftSyncOutcome 一次同步的结果。
type ShiftSyncOutcome struct {
	Profile   ShiftClientProfile
	Changed   bool
	Local     ShiftLocalSnapshot
	Repo      ShiftRepoSyncSnapshot
	RepoErr   string
	LocalErr  string
	NewSynced bool
}

// DiscoverShiftBinary 按显式路径或平台默认目录查找 Shift 可执行文件。
// 找不到返回空串（不是错误：网关可以只靠源码仓库对齐）。
func DiscoverShiftBinary(opts ShiftSyncOptions) string {
	for _, p := range shiftInstallCandidates(opts) {
		if p == "" {
			continue
		}
		if bin := findShiftBinaryIn(p); bin != "" {
			return bin
		}
	}
	return ""
}

func shiftInstallCandidates(opts ShiftSyncOptions) []string {
	if strings.TrimSpace(opts.AppPath) != "" {
		return []string{strings.TrimSpace(opts.AppPath)}
	}
	goos := opts.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	env := opts.Env
	if env == nil {
		env = os.Getenv
	}
	home := opts.HomeDir
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
	}
	var out []string
	switch goos {
	case "windows":
		local := env("LOCALAPPDATA")
		if local != "" {
			out = append(out,
				filepath.Join(local, "Programs", "WorkBuddy Shift"),
				filepath.Join(local, "Programs", "workbuddy-shift"),
				filepath.Join(local, "WorkBuddy Shift"),
				filepath.Join(local, "workbuddy-shift"),
			)
		}
		for _, pf := range []string{env("ProgramFiles"), env("ProgramFiles(x86)"), env("ProgramW6432")} {
			if pf != "" {
				out = append(out,
					filepath.Join(pf, "WorkBuddy Shift"),
					filepath.Join(pf, "workbuddy-shift"),
				)
			}
		}
	case "darwin":
		if home != "" {
			out = append(out,
				filepath.Join(home, "Applications", "WorkBuddy Shift.app"),
				filepath.Join(home, "Applications", "workbuddy-shift.app"),
			)
		}
		out = append(out,
			"/Applications/WorkBuddy Shift.app",
			"/Applications/workbuddy-shift.app",
			"/Applications/WorkBuddy-Shift.app",
		)
	default:
		if home != "" {
			out = append(out, filepath.Join(home, ".local", "bin", "workbuddy-shift-desktop"))
		}
		out = append(out,
			"/usr/bin/workbuddy-shift-desktop",
			"/usr/local/bin/workbuddy-shift-desktop",
			"/opt/WorkBuddy Shift/workbuddy-shift-desktop",
			"/opt/workbuddy-shift/workbuddy-shift-desktop",
		)
	}
	return out
}

// findShiftBinaryIn 在显式文件/安装目录/.app 包内定位可执行文件（目录最多下探 3 层）。
func findShiftBinaryIn(path string) string {
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	if !info.IsDir() {
		return path
	}
	for _, rel := range []string{
		filepath.Join("Contents", "MacOS", "workbuddy-shift-desktop"),
		"workbuddy-shift-desktop",
		"workbuddy-shift-desktop.exe",
		"WorkBuddy Shift.exe",
	} {
		cand := filepath.Join(path, rel)
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			return cand
		}
	}
	root := filepath.Clean(path)
	found := ""
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || found != "" {
			if found != "" {
				return fs.SkipAll
			}
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		depth := strings.Count(filepath.ToSlash(rel), "/")
		if d.IsDir() {
			if depth >= 3 || rel == ".." {
				return filepath.SkipDir
			}
			return nil
		}
		if shiftBinaryNames[strings.ToLower(d.Name())] {
			found = p
			return fs.SkipAll
		}
		return nil
	})
	return found
}

// ReadShiftLocal 读取本地 Shift 可执行文件，提取 UA 候选与版本。
// 文件很大（几十 MB）也只读一次；调用方负责按 mtime/size 缓存。
func ReadShiftLocal(path string, goos string) (ShiftLocalSnapshot, error) {
	st, err := os.Stat(path)
	if err != nil {
		return ShiftLocalSnapshot{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ShiftLocalSnapshot{}, err
	}
	uas := extractShiftUAs(data)
	snap := ShiftLocalSnapshot{
		Found:   true,
		Path:    path,
		Version: detectShiftLocalVersion(path, goos),
		UAs:     uas,
		Size:    st.Size(),
		ModTime: st.ModTime(),
	}
	return snap, nil
}

func extractShiftUAs(data []byte) []string {
	idxs := shiftBinaryUAre.FindAllIndex(data, 64)
	seen := map[string]bool{}
	out := make([]string, 0, len(idxs))
	for _, m := range idxs {
		if len(m) != 2 {
			continue
		}
		ua := strings.TrimSpace(string(data[m[0]:m[1]]))
		if !ValidShiftUA(ua) || seen[ua] {
			continue
		}
		seen[ua] = true
		out = append(out, ua)
	}
	return out
}

func findFirstShiftUA(s string) string {
	return shiftBinaryUAre.FindString(s)
}

// pickLocalShiftUA 在没有源码仓库常量可对照时，从本地二进制里的 UA 候选中选一个。
// Shift 的 DEFAULT_HTTP_USER_AGENT 是 macOS 形态（当前源码在 Windows 构建上也不分平台
// 使用同一常量）；因此优先 macOS 串，其次按 Chrome 主版本取最高，避免选中测试/旧串。
func pickLocalShiftUA(candidates []string) string {
	best := ""
	bestScore := -1
	for _, ua := range candidates {
		if !ValidShiftUA(ua) {
			continue
		}
		score := 0
		if strings.Contains(ua, "(Macintosh; Intel Mac OS X") {
			score += 100000
		}
		if m := shiftChromeVerRe.FindStringSubmatch(ua); len(m) == 2 {
			if v, err := strconv.Atoi(m[1]); err == nil {
				score += v
			}
		}
		if score > bestScore {
			best, bestScore = ua, score
		}
	}
	return best
}

// detectShiftLocalVersion 尽量读本地 Shift 版本（macOS 走 .app/Contents/Info.plist）。
// 其它平台读不到返回空串，不阻塞对齐（版本只用于展示与升级提示）。
func detectShiftLocalVersion(binPath, goos string) string {
	if goos == "" {
		goos = runtime.GOOS
	}
	if goos != "darwin" {
		return ""
	}
	plist := ""
	dir := filepath.Dir(binPath)
	for i := 0; i < 3; i++ {
		if strings.HasSuffix(filepath.Base(dir), ".app") {
			plist = filepath.Join(dir, "Contents", "Info.plist")
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	if plist == "" {
		if filepath.Base(filepath.Dir(dir)) == "MacOS" {
			plist = filepath.Join(filepath.Dir(filepath.Dir(dir)), "Contents", "Info.plist")
		}
	}
	if plist == "" {
		return ""
	}
	raw, err := os.ReadFile(plist)
	if err != nil {
		return ""
	}
	if strings.HasPrefix(string(raw), "<?xml") || strings.HasPrefix(string(raw), "<plist") {
		re := regexp.MustCompile(`(?s)<key>CFBundleShortVersionString</key>\s*<string>([^<]+)</string>`)
		if m := re.FindSubmatch(raw); len(m) == 2 {
			return strings.TrimSpace(string(m[1]))
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "plutil", "-extract", "CFBundleShortVersionString", "raw", "-o", "-", plist).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// SyncShiftProfile 执行一次采集并更新全局档案。ctx 取现行/to 当前时间；不阻塞调用方
// 超过 HTTP 客户端超时（默认 8 秒）。
func SyncShiftProfile(ctx context.Context, opts ShiftSyncOptions) ShiftSyncOutcome {
	prev := CurrentShiftProfile()
	out := ShiftSyncOutcome{Profile: prev}
	goos := opts.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}

	// 1) 本地安装
	if bin := DiscoverShiftBinary(opts); bin != "" {
		snap, err := ReadShiftLocal(bin, goos)
		if err != nil {
			out.LocalErr = err.Error()
		} else {
			out.Local = snap
		}
	}

	// 2) 源码仓库
	base := strings.TrimSpace(opts.BaseURL)
	if base == "" {
		base = DefaultShiftSyncBaseURL
	}
	repo, repoErr := FetchShiftRepo(ctx, opts.Client, base)
	out.Repo = repo
	if repoErr != nil {
		out.RepoErr = repoErr.Error()
	}

	next := prev
	next.Warnings = nil
	if out.Local.Found {
		next.BinaryPath = out.Local.Path
		if out.Local.Version != "" {
			next.LocalVersion = out.Local.Version
		}
	} else {
		next.BinaryPath = ""
		next.LocalVersion = ""
	}

	success := false
	if repoErr == nil {
		success = true
		if repo.Version != "" {
			next.Version = repo.Version
		}
		if repo.UA != "" && ValidShiftUA(repo.UA) {
			switch {
			case !out.Local.Found:
				next.UA = repo.UA
			case len(out.Local.UAs) == 0:
				// 本地二进制里没提取到任何 UA（被裁剪/加壳）：信源码常量。
				next.UA = repo.UA
			case containsString(out.Local.UAs, repo.UA):
				next.UA = repo.UA
			default:
				// 本地装的 Shift 与源码 main 不是同一版本：按本机实际二进制对齐。
				if pick := pickLocalShiftUA(out.Local.UAs); pick != "" {
					next.UA = pick
				}
				next.Warnings = append(next.Warnings,
					fmt.Sprintf("本地 Shift 二进制未包含源码仓库 UA（%s），已按本地二进制提取 UA 对齐", chromeVersionOf(repo.UA)))
			}
		} else {
			next.Warnings = append(next.Warnings, "源码仓库 DEFAULT_HTTP_USER_AGENT 解析失败，沿用上一份 UA")
		}
		if repo.RustlsVersion != "" {
			next.RustlsVersion = repo.RustlsVersion
		}
		if repo.RingVersion != "" {
			next.RingVersion = repo.RingVersion
		}
		if shiftTLSVerified(next.RustlsVersion, next.RingVersion) {
			next.TLSProfile = ShiftTLSProfileRustls023
			next.TLSVerified = true
		} else {
			next.TLSProfile = ShiftTLSProfileUnknown
			next.TLSVerified = false
			next.Warnings = append(next.Warnings, fmt.Sprintf(
				"Shift 源码 TLS 栈为 rustls %s / ring %s，超出已验证档位（rustls 0.23.x + ring 0.17.x）；暂沿用 0.23 ClientHello，建议复核 JA4",
				strings.TrimSpace(next.RustlsVersion), strings.TrimSpace(next.RingVersion)))
		}
		if out.Local.Version != "" && repo.Version != "" && out.Local.Version != repo.Version {
			next.Warnings = append(next.Warnings,
				fmt.Sprintf("本地 Shift 版本 %s 与源码 main 版本 %s 不一致", out.Local.Version, repo.Version))
		}
	} else {
		// 源码仓库不可达：有本地二进制就更新 UA；TLS/版本沿用上次已验证档案。
		if out.Local.Found {
			if pick := pickLocalShiftUA(out.Local.UAs); pick != "" {
				next.UA = pick
				next.Source = "local"
				success = true
			}
			if out.Local.Version != "" {
				next.LocalVersion = out.Local.Version
			}
			next.Warnings = append(next.Warnings, "源码仓库不可达，TLS 档位沿用上次已验证档案："+next.TLSProfile)
		} else {
			// 什么都没拿到：保留上一份档案，只挂警告。
			next.Warnings = append(next.Warnings, "源码仓库不可达且未找到本地 Shift 安装，沿用此前对齐档案")
		}
	}

	if success {
		next.Source = shiftProfileSource(out.Local.Found, repoErr == nil)
		next.SyncedAt = time.Now()
	} else if !out.Local.Found && repoErr != nil {
		// 不改 SyncedAt，面板会显示旧同步时间 + 警告
	}

	if next.Source == "" {
		next.Source = prev.Source
	}

	stored := SetShiftProfile(next)
	out.Profile = stored
	out.NewSynced = success
	out.Changed = shiftProfileCoreChanged(prev, stored)
	return out
}

func chromeVersionOf(ua string) string {
	if m := shiftChromeVerRe.FindStringSubmatch(ua); len(m) == 2 {
		return "Chrome/" + m[1]
	}
	return "未知版本"
}

func shiftProfileSource(localFound, repoOK bool) string {
	switch {
	case localFound && repoOK:
		return "local+github"
	case repoOK:
		return "github"
	case localFound:
		return "local"
	default:
		return "builtin"
	}
}

func shiftTLSVerified(rustlsVer, ringVer string) bool {
	rustlsVer = strings.TrimSpace(rustlsVer)
	ringVer = strings.TrimSpace(ringVer)
	if rustlsVer == "" {
		return false
	}
	if ringVer == "" {
		return strings.HasPrefix(rustlsVer, "0.23.")
	}
	return strings.HasPrefix(rustlsVer, "0.23.") && strings.HasPrefix(ringVer, "0.17.")
}

func shiftProfileCoreChanged(a, b ShiftClientProfile) bool {
	if a.UA != b.UA || a.Version != b.Version || a.LocalVersion != b.LocalVersion ||
		a.RustlsVersion != b.RustlsVersion || a.RingVersion != b.RingVersion ||
		a.TLSProfile != b.TLSProfile || a.TLSVerified != b.TLSVerified ||
		a.Source != b.Source || a.BinaryPath != b.BinaryPath {
		return true
	}
	if len(a.Warnings) != len(b.Warnings) {
		return true
	}
	for i := range a.Warnings {
		if a.Warnings[i] != b.Warnings[i] {
			return true
		}
	}
	return false
}

// shiftProfileEqual 判断两份档案的展示核心字段是否一致（忽略同步时间）。
func shiftProfileEqual(a, b ShiftClientProfile) bool {
	return !shiftProfileCoreChanged(a, b)
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// FetchShiftRepo 拉取并解析 Shift 源码里的公开指纹常量：
// Cargo.toml（workspace 版本）、Cargo.lock（rustls/ring 版本）、
// crates/wb-shift-core/src/modules/config/http.rs（DEFAULT_HTTP_USER_AGENT）。
func FetchShiftRepo(ctx context.Context, client *http.Client, baseURL string) (ShiftRepoSyncSnapshot, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = DefaultShiftSyncBaseURL
	}
	if client == nil {
		client = &http.Client{Timeout: 8 * time.Second}
	}
	files := map[string]string{
		"cargo":   base + "/Cargo.toml",
		"lock":    base + "/Cargo.lock",
		"http_rs": base + "/crates/wb-shift-core/src/modules/config/http.rs",
	}
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
		bodies   = make(map[string]string, len(files))
	)
	for key, u := range files {
		wg.Add(1)
		go func(key, u string) {
			defer wg.Done()
			body, err := fetchShiftText(ctx, client, u)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				return
			}
			bodies[key] = body
		}(key, u)
	}
	wg.Wait()
	if firstErr != nil {
		return ShiftRepoSyncSnapshot{BaseURL: base}, firstErr
	}

	out := ShiftRepoSyncSnapshot{
		BaseURL: base,
		Version: parseWorkspaceVersion(bodies["cargo"]),
		UA:      parseRustStringConst(bodies["http_rs"], "DEFAULT_HTTP_USER_AGENT"),
	}
	if !ValidShiftUA(out.UA) {
		// 常量被改名/换写法时退回文件里第一个浏览器 UA。
		if m := findFirstShiftUA(bodies["http_rs"]); m != "" {
			out.UA = m
		}
	}
	out.RustlsVersion = parseCargoLockVersion(bodies["lock"], "rustls")
	out.RingVersion = parseCargoLockVersion(bodies["lock"], "ring")
	out.Digest = fmt.Sprintf("%x", sha256Short(out.Version+"|"+out.UA+"|"+out.RustlsVersion+"|"+out.RingVersion))
	if out.Version == "" && out.UA == "" && out.RustlsVersion == "" {
		return out, errors.New("源码仓库返回内容无法解析（版本/UA/rustls 均为空）")
	}
	return out, nil
}

func fetchShiftText(ctx context.Context, client *http.Client, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "text/plain, */*")
	req.Header.Set("User-Agent", "workbuddy2api-panel-shift-sync")
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("GET %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET %s: HTTP %d", url, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxShiftSyncBody+1))
	if err != nil {
		return "", fmt.Errorf("GET %s: %w", url, err)
	}
	if len(raw) > maxShiftSyncBody {
		return "", fmt.Errorf("GET %s: 响应超过 %d 字节", url, maxShiftSyncBody)
	}
	return string(raw), nil
}

// parseWorkspaceVersion 取 Cargo.toml 里 [workspace.package] 的 version。
func parseWorkspaceVersion(src string) string {
	inSection := false
	for _, line := range strings.Split(src, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "[") {
			inSection = t == "[workspace.package]"
			continue
		}
		if !inSection {
			continue
		}
		if m := regexp.MustCompile(`^version\s*=\s*"([^"]+)"`).FindStringSubmatch(t); len(m) == 2 {
			return m[1]
		}
	}
	return ""
}

// parseCargoLockVersion 在 Cargo.lock 的 [[package]] 块里按包名找 version。
func parseCargoLockVersion(src, name string) string {
	for _, block := range strings.Split(src, "[[package]]") {
		n := regexp.MustCompile(`(?m)^name\s*=\s*"([^"]+)"`).FindStringSubmatch(block)
		if len(n) != 2 || n[1] != name {
			continue
		}
		if v := regexp.MustCompile(`(?m)^version\s*=\s*"([^"]+)"`).FindStringSubmatch(block); len(v) == 2 {
			return v[1]
		}
	}
	return ""
}

// parseRustStringConst 解析 Rust 源码里 `const NAME: &str = "...";` 的字符串字面量，
// 支持 `\` 续行与常见转义。
func parseRustStringConst(src, name string) string {
	idx := strings.Index(src, name)
	if idx < 0 {
		return ""
	}
	rest := src[idx+len(name):]
	eq := strings.Index(rest, "=")
	if eq < 0 {
		return ""
	}
	rest = rest[eq+1:]
	q := strings.IndexByte(rest, '"')
	if q < 0 {
		return ""
	}
	s, ok := parseRustStringLiteral(rest[q+1:])
	if !ok {
		return ""
	}
	return s
}

func parseRustStringLiteral(src string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(src); i++ {
		c := src[i]
		if c == '"' {
			return b.String(), true
		}
		if c != '\\' {
			b.WriteByte(c)
			continue
		}
		if i+1 >= len(src) {
			return "", false
		}
		i++
		switch src[i] {
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case '\\':
			b.WriteByte('\\')
		case '"':
			b.WriteByte('"')
		case '\'':
			b.WriteByte('\'')
		case '\n':
			// Rust 续行：反斜杠+换行后的空白全部丢弃
			for i+1 < len(src) && (src[i+1] == ' ' || src[i+1] == '\t' || src[i+1] == '\n' || src[i+1] == '\r') {
				i++
			}
		case '\r':
			if i+1 < len(src) && src[i+1] == '\n' {
				i++
			}
			for i+1 < len(src) && (src[i+1] == ' ' || src[i+1] == '\t' || src[i+1] == '\n' || src[i+1] == '\r') {
				i++
			}
		case 'x':
			if i+2 < len(src) {
				if v, err := strconv.ParseUint(src[i+1:i+3], 16, 8); err == nil {
					b.WriteByte(byte(v))
					i += 2
					continue
				}
			}
		default:
			b.WriteByte(src[i])
		}
	}
	return "", false
}

func sha256Short(s string) []byte {
	sum := sha256.Sum256([]byte(s))
	return sum[:12]
}

// LoadShiftProfileFile 读取持久化的对齐档案（不存在或非法返回 false）。
func LoadShiftProfileFile(path string) (ShiftClientProfile, bool) {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return ShiftClientProfile{}, false
	}
	var p ShiftClientProfile
	if err := json.Unmarshal(raw, &p); err != nil {
		return ShiftClientProfile{}, false
	}
	if !ValidShiftUA(p.UA) {
		return ShiftClientProfile{}, false
	}
	if p.TLSProfile == "" {
		p.TLSProfile = ShiftTLSProfileRustls023
	}
	if p.Source == "" {
		p.Source = "local"
	}
	return p, true
}

// SaveShiftProfileFile 写回对齐档案（调用方保证目录存在）。
func SaveShiftProfileFile(path string, p ShiftClientProfile) error {
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}
