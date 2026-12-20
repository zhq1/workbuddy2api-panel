package upstream

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
)

func withCleanShiftProfile(t *testing.T) {
	t.Helper()
	ResetShiftProfile()
	t.Cleanup(ResetShiftProfile)
}

const (
	testShiftUA152  = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/152.0.0.0 Safari/537.36"
	testShiftUA153  = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/153.0.0.0 Safari/537.36"
	testShiftWin124 = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36"
)

func newShiftRepoServer(t *testing.T, version, ua, rustls, ring string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/Cargo.toml", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[workspace.package]\nversion = \"" + version + "\"\n"))
	})
	mux.HandleFunc("/Cargo.lock", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[[package]]\nname = \"rustls\"\nversion = \"" + rustls + "\"\n\n[[package]]\nname = \"ring\"\nversion = \"" + ring + "\"\n"))
	})
	mux.HandleFunc("/crates/wb-shift-core/src/modules/config/http.rs", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("pub const DEFAULT_HTTP_USER_AGENT: &str = \"" + ua + "\";\n"))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func writeFakeShiftBinary(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "workbuddy-shift-desktop")
	if err := os.WriteFile(p, []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// SH-SYNC-01：内置默认档案 UA/TLS 与 0.10.8 基线一致；非法 UA 回落 ShiftUA。
func TestShiftProfileDefaultsAndValidation(t *testing.T) {
	withCleanShiftProfile(t)
	p := CurrentShiftProfile()
	if p.UA != ShiftUA || !p.TLSVerified || p.Source != "builtin" {
		t.Fatalf("default profile = %+v", p)
	}
	for _, bad := range []string{"", "WorkBuddy/5.13.1 WorkBuddy/5.13.1 CLI/2.185.0", "Mozilla/5.0 (Macintosh) Chrome/152", "axios/1.16.1"} {
		if ValidShiftUA(bad) {
			t.Fatalf("UA %q must be rejected", bad)
		}
	}
	got := SetShiftProfile(ShiftClientProfile{UA: "not-a-ua", Source: "github"})
	if got.UA != ShiftUA {
		t.Fatalf("invalid UA must fall back to ShiftUA: %q", got.UA)
	}
	if CurrentShiftUA() != ShiftUA {
		t.Fatal("CurrentShiftUA must return fallback")
	}
}

// SH-SYNC-02：仅源码可用（无本地安装）时直接用源码常量；rustls 0.23 校验通过。
func TestSyncShiftProfileRepoOnly(t *testing.T) {
	withCleanShiftProfile(t)
	srv := newShiftRepoServer(t, "0.11.0", testShiftUA153, "0.23.45", "0.17.15")
	out := SyncShiftProfile(context.Background(), ShiftSyncOptions{
		AppPath: filepath.Join(t.TempDir(), "missing"),
		BaseURL: srv.URL,
		Client:  srv.Client(),
	})
	if out.RepoErr != "" || out.LocalErr != "" {
		t.Fatalf("unexpected errors: repo=%q local=%q", out.RepoErr, out.LocalErr)
	}
	p := out.Profile
	if p.Source != "github" || p.Version != "0.11.0" || p.UA != testShiftUA153 || p.RustlsVersion != "0.23.45" || p.RingVersion != "0.17.15" {
		t.Fatalf("profile = %+v", p)
	}
	if !p.TLSVerified || p.TLSProfile != ShiftTLSProfileRustls023 || len(p.Warnings) != 0 {
		t.Fatalf("tls/profile warnings unexpected: %+v", p)
	}
	if !out.Changed || !out.NewSynced || CurrentShiftUA() != testShiftUA153 {
		t.Fatalf("outcome/current unexpected: changed=%v synced=%v ua=%q", out.Changed, out.NewSynced, CurrentShiftUA())
	}
}

// SH-SYNC-03：源码仓库不可达但有本地二进制 → 取本地 UA（优先 macOS、最高 Chrome 版本），
// TLS 沿用上次已验证档案并告警。
func TestSyncShiftProfileLocalFallback(t *testing.T) {
	withCleanShiftProfile(t)
	bin := writeFakeShiftBinary(t, "junk\x00"+testShiftWin124+"\x00"+testShiftUA153+"\x00tail")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusBadGateway)
	}))
	srv.Close()
	out := SyncShiftProfile(context.Background(), ShiftSyncOptions{
		AppPath: bin,
		BaseURL: srv.URL,
		Client:  &http.Client{Timeout: 500 * time.Millisecond},
		GOOS:    "linux",
	})
	p := out.Profile
	if !out.Local.Found || out.Local.Path != bin || len(out.Local.UAs) != 2 {
		t.Fatalf("local snapshot = %+v", out.Local)
	}
	if p.Source != "local" || p.UA != testShiftUA153 {
		t.Fatalf("local fallback profile = %+v", p)
	}
	if !p.TLSVerified || p.RustlsVersion != "0.23.43" {
		t.Fatalf("tls must keep verified baseline: %+v", p)
	}
	if out.RepoErr == "" || len(p.Warnings) == 0 || !strings.Contains(p.Warnings[0], "源码仓库不可达") {
		t.Fatalf("expected repo warning: err=%q warnings=%v", out.RepoErr, p.Warnings)
	}
}

// SH-SYNC-04：源码 UA 与本地二进制不一致（本地版本较旧）→ 按本地二进制 UA 对齐并告警；
// 源码 UA 出现在本地二进制 → 直接用源码常量且无告警。
func TestSyncShiftProfileRepoLocalMismatchAndMatch(t *testing.T) {
	t.Run("mismatch", func(t *testing.T) {
		withCleanShiftProfile(t)
		bin := writeFakeShiftBinary(t, testShiftUA152)
		srv := newShiftRepoServer(t, "0.11.0", testShiftUA153, "0.23.43", "0.17.14")
		out := SyncShiftProfile(context.Background(), ShiftSyncOptions{AppPath: bin, BaseURL: srv.URL, Client: srv.Client(), GOOS: "linux"})
		p := out.Profile
		if p.UA != testShiftUA152 || p.Source != "local+github" || p.Version != "0.11.0" {
			t.Fatalf("mismatch profile = %+v", p)
		}
		joined := strings.Join(p.Warnings, ";")
		if !strings.Contains(joined, "本地 Shift 二进制未包含源码仓库 UA") || !strings.Contains(joined, "Chrome/153") {
			t.Fatalf("missing mismatch warning: %v", p.Warnings)
		}
	})
	t.Run("match", func(t *testing.T) {
		withCleanShiftProfile(t)
		bin := writeFakeShiftBinary(t, "prefix "+testShiftUA153+" suffix")
		srv := newShiftRepoServer(t, "0.11.0", testShiftUA153, "0.23.43", "0.17.14")
		out := SyncShiftProfile(context.Background(), ShiftSyncOptions{AppPath: bin, BaseURL: srv.URL, Client: srv.Client(), GOOS: "linux"})
		p := out.Profile
		if p.UA != testShiftUA153 || p.Source != "local+github" {
			t.Fatalf("match profile = %+v", p)
		}
		if len(p.Warnings) != 0 {
			t.Fatalf("match must not warn: %v", p.Warnings)
		}
	})
}

// SH-SYNC-05：rustls/ring 超出已验证档位 → TLSVerified=false、TLSProfile=unknown 并告警；
// 0.23.x + ring 0.17.x 仍视为已验证。
func TestSyncShiftProfileTLSVerification(t *testing.T) {
	cases := []struct {
		id         string
		rustls     string
		ring       string
		verified   bool
		wantInWarn string
	}{
		{"0.23-patch", "0.23.99", "0.17.20", true, ""},
		{"rustls-0.24", "0.24.0", "0.17.14", false, "rustls 0.24.0"},
		{"ring-0.18", "0.23.43", "0.18.0", false, "ring 0.18.0"},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			withCleanShiftProfile(t)
			srv := newShiftRepoServer(t, "0.11.0", testShiftUA153, tc.rustls, tc.ring)
			out := SyncShiftProfile(context.Background(), ShiftSyncOptions{
				AppPath: filepath.Join(t.TempDir(), "missing"),
				BaseURL: srv.URL,
				Client:  srv.Client(),
			})
			p := out.Profile
			if p.TLSVerified != tc.verified {
				t.Fatalf("TLSVerified = %v want %v (profile=%+v)", p.TLSVerified, tc.verified, p)
			}
			if tc.verified {
				if p.TLSProfile != ShiftTLSProfileRustls023 || len(p.Warnings) != 0 {
					t.Fatalf("verified profile unexpected: %+v", p)
				}
				return
			}
			if p.TLSProfile != ShiftTLSProfileUnknown {
				t.Fatalf("TLSProfile = %q want unknown", p.TLSProfile)
			}
			joined := strings.Join(p.Warnings, ";")
			if !strings.Contains(joined, tc.wantInWarn) || !strings.Contains(joined, "建议复核 JA4") {
				t.Fatalf("missing unverified warning %q: %v", tc.wantInWarn, p.Warnings)
			}
		})
	}
}

// SH-SYNC-06：同步失败不降级：保留上一份成功档案与 SyncedAt，只追加警告。
func TestSyncShiftProfileFailureKeepsPrevious(t *testing.T) {
	withCleanShiftProfile(t)
	srv := newShiftRepoServer(t, "0.11.0", testShiftUA153, "0.23.45", "0.17.15")
	first := SyncShiftProfile(context.Background(), ShiftSyncOptions{
		AppPath: filepath.Join(t.TempDir(), "missing"),
		BaseURL: srv.URL,
		Client:  srv.Client(),
	})
	if !first.NewSynced {
		t.Fatalf("first sync should succeed: %+v", first)
	}
	prevSynced := first.Profile.SyncedAt

	fail := SyncShiftProfile(context.Background(), ShiftSyncOptions{
		AppPath: filepath.Join(t.TempDir(), "missing"),
		BaseURL: "http://127.0.0.1:1",
		Client:  &http.Client{Timeout: 300 * time.Millisecond},
	})
	p := fail.Profile
	if fail.NewSynced {
		t.Fatal("failure sync must not mark NewSynced")
	}
	if p.UA != testShiftUA153 || p.Version != "0.11.0" || p.RustlsVersion != "0.23.45" || !p.SyncedAt.Equal(prevSynced) {
		t.Fatalf("failed sync degraded previous profile: %+v", p)
	}
	if len(p.Warnings) == 0 || !strings.Contains(p.Warnings[0], "沿用此前对齐档案") {
		t.Fatalf("missing degraded warning: %v", p.Warnings)
	}
}

// SH-SYNC-07：平台路径探测（Windows 默认目录、macOS .app 包、显式覆盖优先）。
func TestDiscoverShiftBinaryPlatforms(t *testing.T) {
	t.Run("windows-default", func(t *testing.T) {
		root := t.TempDir()
		binDir := filepath.Join(root, "Programs", "WorkBuddy Shift")
		if err := os.MkdirAll(binDir, 0o700); err != nil {
			t.Fatal(err)
		}
		exe := filepath.Join(binDir, "workbuddy-shift-desktop.exe")
		if err := os.WriteFile(exe, []byte("fake"), 0o700); err != nil {
			t.Fatal(err)
		}
		got := DiscoverShiftBinary(ShiftSyncOptions{
			GOOS: "windows",
			Env: func(k string) string {
				if k == "LOCALAPPDATA" {
					return root
				}
				return ""
			},
		})
		if got != exe {
			t.Fatalf("windows discover = %q want %q", got, exe)
		}
	})
	t.Run("macos-app-override", func(t *testing.T) {
		app := filepath.Join(t.TempDir(), "WorkBuddy Shift.app")
		mac := filepath.Join(app, "Contents", "MacOS")
		if err := os.MkdirAll(mac, 0o700); err != nil {
			t.Fatal(err)
		}
		bin := filepath.Join(mac, "workbuddy-shift-desktop")
		if err := os.WriteFile(bin, []byte("fake"), 0o700); err != nil {
			t.Fatal(err)
		}
		got := DiscoverShiftBinary(ShiftSyncOptions{AppPath: app, GOOS: "darwin"})
		if got != bin {
			t.Fatalf("app override discover = %q want %q", got, bin)
		}
	})
	t.Run("explicit-missing-not-fallback", func(t *testing.T) {
		got := DiscoverShiftBinary(ShiftSyncOptions{AppPath: filepath.Join(t.TempDir(), "nope"), GOOS: "darwin", HomeDir: t.TempDir()})
		if got != "" {
			t.Fatalf("explicit missing path must not fall back: %q", got)
		}
	})
}

// SH-SYNC-08：Rust 字符串常量解析支持续行与转义；Cargo.toml / Cargo.lock 解析正确。
func TestShiftSourceParsers(t *testing.T) {
	src := "const DEFAULT_HTTP_USER_AGENT: &str = \"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) \\\n    AppleWebKit/537.36 (KHTML, like Gecko) Chrome/154.0.0.0 Safari/537.36\";\n"
	got := parseRustStringConst(src, "DEFAULT_HTTP_USER_AGENT")
	if got != "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/154.0.0.0 Safari/537.36" {
		t.Fatalf("rust const = %q", got)
	}
	if esc := parseRustStringConst(`const X: &str = "a\"b\\c";`, "X"); esc != `a"b\c` {
		t.Fatalf("escape parse = %q", esc)
	}
	if v := parseWorkspaceVersion("[package]\nname=\"x\"\nversion=\"9.9.9\"\n[workspace.package]\nversion = \"0.12.1\"\n"); v != "0.12.1" {
		t.Fatalf("workspace version = %q", v)
	}
	lock := "[[package]]\nname = \"other\"\nversion = \"1.0.0\"\n\n[[package]]\nname = \"rustls\"\nversion = \"0.23.43\"\n"
	if v := parseCargoLockVersion(lock, "rustls"); v != "0.23.43" {
		t.Fatalf("lock rustls = %q", v)
	}
	if v := parseCargoLockVersion(lock, "ring"); v != "" {
		t.Fatalf("missing lock pkg = %q", v)
	}
	// 二进制相邻数字不得被 Safari 版本正则吞入（真机抓包实测出现过 Safari/537.3610105）。
	raw := []byte("x" + testShiftWin124 + "10105" + "y")
	uas := extractShiftUAs(raw)
	if len(uas) != 1 || uas[0] != testShiftWin124 {
		t.Fatalf("binary UA extraction must bound version digits: %v", uas)
	}
}

// SH-SYNC-09：档案更新后借用对齐号全路径 UA 跟随新 UA；未借用/未对齐不受影响。
func TestShiftProfileDynamicUAInHeaders(t *testing.T) {
	withCleanShiftProfile(t)
	c := New()
	c.ShiftBorrowAlign = true
	borrowed := &auth.Auth{UID: "u-shift", AccessToken: "own", RefreshToken: "rt", Nickname: "s"}
	borrowed.SetBorrowedAccessToken("shift-at")
	own := &auth.Auth{UID: "u-own", AccessToken: "own2", RefreshToken: "rt2", Nickname: "o"}

	setCustom := SetShiftProfile(ShiftClientProfile{
		UA: testShiftUA153, Version: "0.11.0", RustlsVersion: "0.23.45", RingVersion: "0.17.15",
		TLSProfile: ShiftTLSProfileRustls023, TLSVerified: true, Source: "github", SyncedAt: time.Now(),
	})
	if setCustom.UA != testShiftUA153 {
		t.Fatalf("set profile = %+v", setCustom)
	}
	for _, tc := range []struct {
		name string
		ua   func() string
	}{
		{"chat", func() string {
			r := httptest.NewRequest("POST", "https://www.workbuddy.cn/v2/chat/completions", nil)
			c.ChatHeaders(r, borrowed, "", ChatMeta{})
			return r.Header.Get("User-Agent")
		}},
		{"billing", func() string {
			r := httptest.NewRequest("POST", "https://www.workbuddy.cn/billing/meter/daily-checkin", nil)
			c.BillingHeaders(r, borrowed)
			return r.Header.Get("User-Agent")
		}},
		{"common", func() string {
			r := httptest.NewRequest("POST", "https://www.workbuddy.cn/v2/report", nil)
			c.CommonHeaders(r, borrowed)
			return r.Header.Get("User-Agent")
		}},
		{"desktop", func() string { return c.desktopUA(borrowed) }},
	} {
		if got := tc.ua(); got != testShiftUA153 {
			t.Errorf("%s aligned UA = %q want new profile UA", tc.name, got)
		}
	}
	ownReq := httptest.NewRequest("POST", "https://www.workbuddy.cn/v2/chat/completions", nil)
	c.ChatHeaders(ownReq, own, "", ChatMeta{})
	if got := ownReq.Header.Get("User-Agent"); got == testShiftUA153 || strings.Contains(got, "Chrome/153") {
		t.Fatalf("own account must not use Shift UA: %q", got)
	}
	// 对齐开关关闭再切回默认档案：UA 回到 WorkBuddy 三段式。
	c.ShiftBorrowAlign = false
	r := httptest.NewRequest("POST", "https://www.workbuddy.cn/v2/chat/completions", nil)
	c.ChatHeaders(r, borrowed, "", ChatMeta{})
	if got := r.Header.Get("User-Agent"); strings.Contains(got, "Chrome/153") {
		t.Fatalf("align disabled must not leak profile UA: %q", got)
	}
}
