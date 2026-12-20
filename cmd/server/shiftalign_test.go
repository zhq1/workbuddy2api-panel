package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/upstream"
)

func newAlignTestConfig(dir string) *Config {
	cfg, _ := ParseConfig([]byte(`{}`))
	cfg.StateFile = filepath.Join(dir, "state.json")
	cfg.Pool.ShiftBorrow.Enabled = true
	cfg.Pool.ShiftBorrow.AlignClientIdentity = true
	cfg.Pool.ShiftBorrow.AlignAutoSync = true
	cfg.Pool.ShiftBorrow.ShiftAppPath = filepath.Join(dir, "no-such-shift")
	return cfg
}

func newAlignRepoServer(t *testing.T, ua string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/Cargo.toml", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[workspace.package]\nversion = \"0.11.0\"\n"))
	})
	mux.HandleFunc("/Cargo.lock", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[[package]]\nname = \"rustls\"\nversion = \"0.23.45\"\n\n[[package]]\nname = \"ring\"\nversion = \"0.17.15\"\n"))
	})
	mux.HandleFunc("/crates/wb-shift-core/src/modules/config/http.rs", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("pub const DEFAULT_HTTP_USER_AGENT: &str = \"" + ua + "\";\n"))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// AS-01：自动同步启动条件与门矩阵——任一开关关闭都不启动。
func TestShiftAlignActiveMatrix(t *testing.T) {
	base := newAlignTestConfig(t.TempDir())
	for _, tc := range []struct {
		id           string
		enabled      bool
		align        bool
		auto         bool
		alignEnabled bool
		want         bool
	}{
		{"all-on", true, true, true, true, true},
		{"borrow-off", false, true, true, true, false},
		{"align-off", true, false, true, true, false},
		{"auto-off", true, true, false, true, false},
		{"runtime-align-false", true, true, true, false, false},
	} {
		t.Run(tc.id, func(t *testing.T) {
			cfg := *base
			cfg.Pool.ShiftBorrow.Enabled = tc.enabled
			cfg.Pool.ShiftBorrow.AlignClientIdentity = tc.align
			cfg.Pool.ShiftBorrow.AlignAutoSync = tc.auto
			if got := shiftAlignActive(&cfg, tc.alignEnabled); got != tc.want {
				t.Fatalf("shiftAlignActive = %v want %v", got, tc.want)
			}
		})
	}
}

// AS-02：LoadPersisted 恢复档案到 upstream；文件缺失/损坏/非法 UA 时静默忽略。
func TestShiftAlignLoadPersisted(t *testing.T) {
	upstream.ResetShiftProfile()
	t.Cleanup(upstream.ResetShiftProfile)
	dir := t.TempDir()
	cfg := newAlignTestConfig(dir)
	syncer := newShiftAlignSyncer(cfg)

	if syncer.LoadPersisted() {
		t.Fatal("missing file must not load")
	}
	// 非法 UA 的档案必须忽略
	bad := `{"ua":"WorkBuddy/5.13.1","source":"local"}`
	if err := os.WriteFile(syncer.profilePath(), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if syncer.LoadPersisted() {
		t.Fatal("invalid UA profile must be ignored")
	}
	if err := os.WriteFile(syncer.profilePath(), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if syncer.LoadPersisted() {
		t.Fatal("corrupted file must be ignored")
	}
	wantUA := "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/153.0.0.0 Safari/537.36"
	p := upstream.ShiftClientProfile{
		Version: "0.11.0", UA: wantUA, RustlsVersion: "0.23.45", RingVersion: "0.17.15",
		TLSProfile: upstream.ShiftTLSProfileRustls023, TLSVerified: true, Source: "github",
		SyncedAt: time.Now().Truncate(time.Second),
	}
	if err := syncer.saveProfile(p); err != nil {
		t.Fatal(err)
	}
	if !syncer.LoadPersisted() {
		t.Fatal("valid profile must load")
	}
	got := upstream.CurrentShiftProfile()
	if got.UA != wantUA || got.Source != "github" || got.Version != "0.11.0" {
		t.Fatalf("loaded profile = %+v", got)
	}
}

// AS-03：SyncNow 同步源码仓库、更新 upstream 档案并落盘；结果字段与磁盘一致。
func TestShiftAlignSyncNowPersists(t *testing.T) {
	upstream.ResetShiftProfile()
	t.Cleanup(upstream.ResetShiftProfile)
	dir := t.TempDir()
	cfg := newAlignTestConfig(dir)
	wantUA := "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/154.0.0.0 Safari/537.36"
	srv := newAlignRepoServer(t, wantUA)
	cfg.Pool.ShiftBorrow.AlignSyncBaseURL = srv.URL
	syncer := newShiftAlignSyncer(cfg)
	syncer.client = srv.Client()

	out := syncer.SyncNow(context.Background(), "test")
	if out.RepoErr != "" || !out.NewSynced || !out.Changed {
		t.Fatalf("sync outcome unexpected: %+v", out)
	}
	if out.Profile.UA != wantUA || out.Profile.Source != "github" || out.Profile.Version != "0.11.0" {
		t.Fatalf("profile = %+v", out.Profile)
	}
	if got := upstream.CurrentShiftUA(); got != wantUA {
		t.Fatalf("runtime UA = %q want %q", got, wantUA)
	}
	saved, ok := upstream.LoadShiftProfileFile(syncer.profilePath())
	if !ok || saved.UA != wantUA || saved.Source != "github" || saved.TLSProfile != upstream.ShiftTLSProfileRustls023 {
		t.Fatalf("persisted profile = %+v ok=%v", saved, ok)
	}
	// 第二次相同的同步：核心字段未变（Changed=false），但仍算成功且刷新落盘时间。
	time.Sleep(5 * time.Millisecond)
	out2 := syncer.SyncNow(context.Background(), "test")
	if !out2.NewSynced || out2.Changed {
		t.Fatalf("second sync should be stable: changed=%v synced=%v", out2.Changed, out2.NewSynced)
	}
	saved2, _ := upstream.LoadShiftProfileFile(syncer.profilePath())
	if !saved2.SyncedAt.After(saved.SyncedAt) {
		t.Fatalf("synced_at not refreshed: %v -> %v", saved.SyncedAt, saved2.SyncedAt)
	}
}

// AS-04：统计接口附带对齐档案摘要（启用状态、自动同步开关、当前 profile）。
func TestAddShiftAlignStats(t *testing.T) {
	upstream.ResetShiftProfile()
	t.Cleanup(upstream.ResetShiftProfile)
	cfg := newAlignTestConfig(t.TempDir())
	s := map[string]any{"enabled": true}
	addShiftAlignStats(s, true, cfg)
	if s["align_enabled"] != true || s["align_auto_sync"] != true || s["align_auto_active"] != true {
		t.Fatalf("stats flags unexpected: %+v", s)
	}
	prof, ok := s["align_profile"].(upstream.ShiftClientProfile)
	if !ok || prof.UA != upstream.ShiftUA {
		t.Fatalf("align_profile missing: %#v", s["align_profile"])
	}
	s2 := map[string]any{}
	addShiftAlignStats(s2, false, cfg)
	if s2["align_enabled"] != false || s2["align_auto_active"] != false {
		t.Fatalf("disabled stats unexpected: %+v", s2)
	}
	if !strings.Contains(upstream.ShiftJA4, "t13d0") {
		t.Fatal("ShiftJA4 constant drifted")
	}
}
