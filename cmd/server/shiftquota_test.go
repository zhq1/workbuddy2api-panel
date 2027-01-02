package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
	"time"
)

func quotaTestCfg(t *testing.T, serverURL string, source string) (*Config, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := &Config{}
	cfg.Pool.ShiftBorrow.Enabled = true
	cfg.Pool.ShiftBorrow.CreditSnapshotEnabled = true
	cfg.Pool.ShiftBorrow.ShiftDir = dir
	cfg.Pool.ShiftBorrow.QuotaSource = source
	cfg.Pool.ShiftBorrow.ShiftServerURL = serverURL
	return cfg, dir
}

// SQ-01 Shift API 在线优先：auto + Shift 在线 → source=shift，结果进缓存。
func TestShiftQuotaFetcherPrefersShiftAPI(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/rate-limits/quota-progress" {
			hits++
			var body struct {
				AccountIDs []string `json:"accountIds"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.AccountIDs) != 1 || body.AccountIDs[0] != "uid-a" {
				t.Errorf("accountIds=%v want [uid-a]", body.AccountIDs)
			}
			_, _ = w.Write([]byte(`{"accounts":[{"accountId":"uid-a","ok":true,"fetchedAt":1,"models":[
 {"model":"deepseek-v4.1-flash","status":"normal","percent":70,"remainingPercent":30,"resetAt":0,"limited":false},
 {"model":"glm-5.3-flash","status":"exhausted","percent":100,"remainingPercent":0,"resetAt":1893456000000,"limited":true}]}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	cfg, _ := quotaTestCfg(t, srv.URL, "auto")
	f := newShiftQuotaFetcher(cfg)
	models, source, ok := f.Progress(context.Background(), "uid-a", "tok", "https://www.codebuddy.cn")
	if !ok || source != "shift" {
		t.Fatalf("source=%s ok=%v want shift/true", source, ok)
	}
	if len(models) != 2 || models[1].RemainingPercent != 0 || !models[1].Limited {
		t.Fatalf("models=%+v", models)
	}
	// 命中缓存：Shift 不再被调用。
	if _, _, ok := f.Progress(context.Background(), "uid-a", "tok", "https://www.codebuddy.cn"); !ok {
		t.Fatal("cached hit lost")
	}
	if hits != 1 {
		t.Fatalf("shift api hits=%d want 1", hits)
	}
}

// SQ-02 Shift 离线 → 面板自采：auto + 探测失败 → 调官方只读进度，source=self。
func TestShiftQuotaFetcherFallsBackToSelf(t *testing.T) {
	var hits int
	official := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path != "/v2/chat/rate-limit/progress" {
			t.Errorf("path=%s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer tok-self" {
			t.Errorf("auth=%q", got)
		}
		if got := r.Header.Get("X-Client-Platform"); got != "web" {
			t.Errorf("platform=%q", got)
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{"models":[{"model":"hy4.1-flash","status":"normal","percent":100,"reset_at":1893456000.0}]}}`))
	}))
	defer official.Close()
	cfg, _ := quotaTestCfg(t, "http://127.0.0.1:1", "auto") // Shift 探测必失败
	f := newShiftQuotaFetcher(cfg)
	models, source, ok := f.Progress(context.Background(), "uid-a", "tok-self", official.URL)
	if !ok || source != "self" {
		t.Fatalf("source=%s ok=%v want self/true", source, ok)
	}
	if len(models) != 1 || models[0].RemainingPercent != 0 || models[0].ResetAt != 1893456000000 {
		t.Fatalf("models=%+v", models)
	}
	if hits != 1 {
		t.Fatalf("official hits=%d want 1", hits)
	}
}

// SQ-03 quota_source=shift：Shift 离线不自采；shift 模式在线仍走 Shift。
func TestShiftQuotaFetcherSourcePolicy(t *testing.T) {
	official := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("shift mode must not call official api")
	}))
	defer official.Close()
	cfg, _ := quotaTestCfg(t, "http://127.0.0.1:1", "shift")
	f := newShiftQuotaFetcher(cfg)
	if _, _, ok := f.Progress(context.Background(), "uid-a", "tok", official.URL); ok {
		t.Fatal("shift mode offline must return no data")
	}

	// off：fetcher 为 nil（额度路径整体关闭）。
	cfgOff, _ := quotaTestCfg(t, "", "off")
	if newShiftQuotaFetcher(cfgOff) != nil {
		t.Fatal("off mode must disable fetcher")
	}

	// self：即使 Shift 在线也自采。
	shiftSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/status" {
			w.WriteHeader(200)
			return
		}
		t.Error("self mode must not call shift quota api")
	}))
	defer shiftSrv.Close()
	official2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{"models":[]}}`))
	}))
	defer official2.Close()
	cfgSelf, _ := quotaTestCfg(t, shiftSrv.URL, "self")
	f2 := newShiftQuotaFetcher(cfgSelf)
	if _, source, ok := f2.Progress(context.Background(), "uid-a", "tok", official2.URL); !ok || source != "self" {
		t.Fatalf("self mode source=%s ok=%v", source, ok)
	}
}

// SQ-04 parseQuotaProgress：code!=0 报错、percent 折算、秒级 reset_at 换毫秒。
func TestParseQuotaProgress(t *testing.T) {
	if _, err := parseQuotaProgress([]byte(`{"code":600,"msg":"boom"}`)); err == nil {
		t.Fatal("code!=0 must error")
	}
	models, err := parseQuotaProgress([]byte(`{"code":0,"data":{"models":[
 {"model":"m1","status":"normal","percent":30,"reset_at":1893456000.5},
 {"model":"m2","status":"exhausted","percent":40,"reset_at":0}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0].RemainingPercent != 70 || models[0].ResetAt != 1893456000500 {
		t.Fatalf("models=%+v", models)
	}
	if models[1].RemainingPercent != 0 || !models[1].Limited {
		t.Fatalf("exhausted=%+v", models[1])
	}
}

// SQ-05 自采目标：借用号取 Shift AT 与域基址；吊销/过期号不自采。
func TestShiftSelfQuotaTarget(t *testing.T) {
	cfg, dir := quotaTestCfg(t, "", "auto")
	accounts := `[{"id":"id-a","uid":"uid-a","access_token":"tok-a","variant":"cn","domain":"www.codebuddy.cn","expiresAt":1893456000000},
 {"id":"id-b","uid":"uid-b","access_token":"tok-b","variant":"global","domain":"www.workbuddy.ai","expiresAt":1000},
 {"id":"id-c","uid":"uid-c","access_token":"tok-c","variant":"cn","domain":"www.codebuddy.cn","needs_relogin":true}]`
	if err := os.WriteFile(filepath.Join(dir, "accounts.json"), []byte(accounts), 0o600); err != nil {
		t.Fatal(err)
	}
	tok, base := shiftSelfQuotaTarget(cfg, "uid-a")
	if tok != "tok-a" || base != "https://www.codebuddy.cn" {
		t.Fatalf("uid-a=%q %q", tok, base)
	}
	if tok, base := shiftSelfQuotaTarget(cfg, "uid-b"); tok != "" || base != "" {
		t.Fatalf("expired uid-b=%q %q want empty", tok, base)
	}
	if tok, _ := shiftSelfQuotaTarget(cfg, "uid-c"); tok != "" {
		t.Fatal("needsRelogin must not self-query")
	}
	if tok, _ := shiftSelfQuotaTarget(cfg, "uid-x"); tok != "" {
		t.Fatal("unknown uid must not self-query")
	}
}

// SQ-06 mergeShiftRateRows / finalize：同模型更晚者胜、过期过滤、排序截断。
func TestMergeShiftRateRows(t *testing.T) {
	now := time.Now()
	base := []pool.RateLimitedModel{{Model: "m1", ResetAt: now.Add(time.Hour)}, {Model: "m2", ResetAt: now.Add(3 * time.Hour)}}
	extra := []pool.RateLimitedModel{{Model: "m1", ResetAt: now.Add(2 * time.Hour)}, {Model: "m3", ResetAt: now.Add(time.Hour)}, {Model: "m0", ResetAt: now.Add(-time.Minute)}}
	merged := mergeShiftRateRows(base, extra)
	kept := finalizeShiftRateRows(merged, now)
	if len(kept) != 3 {
		t.Fatalf("kept=%d want 3: %+v", len(kept), kept)
	}
	if kept[0].Model != "m3" || kept[1].Model != "m1" || kept[2].Model != "m2" {
		t.Fatalf("order=%v", []string{kept[0].Model, kept[1].Model, kept[2].Model})
	}
	if kept[1].ResetAt.Before(now.Add(2 * time.Hour)) {
		t.Fatalf("m1 must keep later resetAt: %v", kept[1].ResetAt)
	}
}

// SQ-07 applyExt：额度用完 → 追加「来自 官方额度」限流行；quota 字段带来源。
func TestApplyExtQuotaRows(t *testing.T) {
	cfg, dir := shiftDisplayTestCfg(t)
	writeShiftDisplayFixtures(t, dir, shiftDisplayAccounts, `[]`, shiftDisplayRates(time.Now().UnixMilli()), shiftDisplayLinks)
	r := newShiftDisplayReader(cfg)
	if r.Info("uid-a") == nil {
		t.Fatal("base info nil")
	}
	future := time.Now().Add(2 * time.Hour).UnixMilli()
	r.SetQuotaSnapshot("uid-a", []shiftQuotaModel{
		{Model: "deepseek-v4.1-flash", RemainingPercent: 30},
		{Model: "glm-5.3-flash", RemainingPercent: 0, ResetAt: future, Limited: true},
	}, "shift")
	a := r.Info("uid-a")
	if a == nil || a.QuotaSource != "shift" || len(a.Quota) != 2 {
		t.Fatalf("quota=%+v source=%s", a.Quota, a.QuotaSource)
	}
	var limitedRow *pool.RateLimitedModel
	for i := range a.RateLimited {
		if a.RateLimited[i].Model == "glm-5.3-flash" {
			limitedRow = (*pool.RateLimitedModel)(&a.RateLimited[i])
		}
	}
	if limitedRow == nil || !strings.Contains(limitedRow.Reason, "来自 官方额度") {
		t.Fatalf("quota-limited row missing: %+v", a.RateLimited)
	}
}
