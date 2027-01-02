// shiftquota.go 模型额度/限流数据的「双源」供给（P1）。
//
// 数据源优先级（pool.shift_borrow.quota_source，缺省 auto）：
//
//  1. Shift 本地服务在线（GET /api/status，500ms 超时，30s 探测缓存）
//     → POST /api/rate-limits/quota-progress（Shift 自己维护 120s 缓存）。
//  2. Shift 离线 → 面板自采：用账号当前 access token 直连官方
//     POST {api}/v2/chat/rate-limit/progress（只读：不 refresh、不 authorize、
//     不写 Shift 目录；120s 成功缓存 / 20s 失败缓存，最多 4 并发）。
//  3. 两者都拿不到 → 不产出额度行，限流仍回落 Shift 文件/网关自身（既有行为）。
//
// 与 Shift 同一套口径：候选模型 = 内置清单（接口只返回开通了免费额度的模型）；
// 「用完」只按剩余 0% 判定；resetAt 缺失或已过期不展示。
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	shiftDefaultServerURL = "http://127.0.0.1:57910"
	shiftProbeTimeout     = 500 * time.Millisecond
	shiftProbeTTL         = 30 * time.Second
	quotaOKTTL            = 120 * time.Second
	quotaErrTTL           = 20 * time.Second
	quotaConcurrency      = 4
	quotaSelfTimeout      = 6 * time.Second
	quotaShiftTimeout     = 6 * time.Second
)

// shiftQuotaModel 官方免费额度进度条目（与 Shift 前端同形状）。
type shiftQuotaModel struct {
	Model            string `json:"model"`
	Status           string `json:"status,omitempty"`
	Percent          int    `json:"percent,omitempty"`
	RemainingPercent int    `json:"remaining_percent"`
	ResetAt          int64  `json:"reset_at,omitempty"` // 毫秒；0 = 无活动窗口
	Limited          bool   `json:"limited"`
}

// quotaSelfEnabled 是否允许面板自采（quota_source ∈ auto/self）。
func quotaSelfEnabled(source string) bool {
	return source == "auto" || source == "self"
}

// quotaShiftEnabled 是否允许调 Shift 额度 API（quota_source ∈ auto/shift）。
func quotaShiftEnabled(source string) bool {
	return source == "auto" || source == "shift"
}

// shiftQuotaFetcher 双源额度供给。零值不可用；New 后由后台循环驱动。
type shiftQuotaFetcher struct {
	mu       sync.Mutex
	source   string       // auto/shift/self/off（normalize 后）
	server   string       // Shift 本地服务根地址
	http     *http.Client // Shift API 用
	probeAt  time.Time    // 在线探测缓存
	online   bool         // 最近一次探测结果
	cache    map[string]shiftQuotaCacheEntry
	inflight chan struct{} // 自采并发闸（容量 quotaConcurrency）
	now      func() time.Time
}

type shiftQuotaCacheEntry struct {
	at     time.Time
	ok     bool
	models []shiftQuotaModel
	err    string
}

func newShiftQuotaFetcher(cfg *Config) *shiftQuotaFetcher {
	if cfg == nil || !cfg.Pool.ShiftBorrow.Enabled {
		return nil
	}
	source := cfg.Pool.ShiftBorrow.QuotaSource
	if source == "" {
		source = "auto"
	}
	if !quotaSelfEnabled(source) && !quotaShiftEnabled(source) { // off
		return nil
	}
	server := strings.TrimRight(cfg.Pool.ShiftBorrow.ShiftServerURL, "/")
	if server == "" {
		server = shiftDefaultServerURL
	}
	return &shiftQuotaFetcher{
		source:   source,
		server:   server,
		http:     &http.Client{Timeout: quotaShiftTimeout},
		cache:    map[string]shiftQuotaCacheEntry{},
		inflight: make(chan struct{}, quotaConcurrency),
		now:      time.Now,
	}
}

// probeOnline 探测 Shift 本地服务是否在线（带 30s 缓存）。
func (f *shiftQuotaFetcher) probeOnline(ctx context.Context) bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	if f.now().Sub(f.probeAt) < shiftProbeTTL {
		online := f.online
		f.mu.Unlock()
		return online
	}
	f.mu.Unlock()

	client := &http.Client{Timeout: shiftProbeTimeout}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.server+"/api/status", nil)
	if err != nil {
		f.setOnline(false)
		return false
	}
	resp, err := client.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	online := err == nil && resp.StatusCode >= 200 && resp.StatusCode < 500
	f.setOnline(online)
	return online
}

func (f *shiftQuotaFetcher) setOnline(v bool) {
	f.mu.Lock()
	f.probeAt = f.now()
	f.online = v
	f.mu.Unlock()
}

// Progress 返回 uid 的额度进度：优先 Shift API，回落自采。结果带缓存。
// 返回 (models, source, ok)；ok=false 表示本轮无可用数据（不产出额度行）。
func (f *shiftQuotaFetcher) Progress(ctx context.Context, uid, accessToken, apiBase string) ([]shiftQuotaModel, string, bool) {
	if f == nil || uid == "" {
		return nil, "", false
	}
	if hit, ok := f.cached(uid); ok {
		return hit.models, hitSource(f, uid), hit.ok
	}

	// 1) Shift 在线 → Shift API（批量接口按 accountId 查询，这里逐 uid 调用，
	//    Shift 侧自己有 120s 缓存；面板再叠一层缓存，重复调用零成本）。
	if quotaShiftEnabled(f.source) && f.probeOnline(ctx) {
		if models, err := f.shiftProgress(ctx, uid); err == nil {
			f.store(uid, true, models, "")
			return models, "shift", true
		}
	}
	// 2) Shift 离线 / shift 模式下接口失败 → 自采（只读官方进度）。
	if quotaSelfEnabled(f.source) && accessToken != "" && apiBase != "" {
		models, err := f.selfProgress(ctx, uid, accessToken, apiBase)
		if err == nil {
			f.store(uid, true, models, "")
			return models, "self", true
		}
		f.store(uid, false, nil, err.Error())
		return nil, "", false
	}
	// 3) shift 模式但 Shift 不在线：不自采，也不缓存失败（下一轮再试 Shift）。
	return nil, "", false
}

func hitSource(f *shiftQuotaFetcher, uid string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	e := f.cache[uid]
	if !e.ok {
		return ""
	}
	if f.online {
		return "shift"
	}
	return "self"
}

func (f *shiftQuotaFetcher) cached(uid string) (shiftQuotaCacheEntry, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.cache[uid]
	if !ok {
		return shiftQuotaCacheEntry{}, false
	}
	ttl := quotaOKTTL
	if !e.ok {
		ttl = quotaErrTTL
	}
	return e, f.now().Sub(e.at) < ttl
}

func (f *shiftQuotaFetcher) store(uid string, ok bool, models []shiftQuotaModel, errMsg string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cache[uid] = shiftQuotaCacheEntry{at: f.now(), ok: ok, models: models, err: errMsg}
}

// shiftProgress 调 Shift 本地 API：POST /api/rate-limits/quota-progress。
// 入参按 Shift DTO 是 camelCase `accountIds`；返回按 accountId 聚合。
func (f *shiftQuotaFetcher) shiftProgress(ctx context.Context, uid string) ([]shiftQuotaModel, error) {
	body, _ := json.Marshal(map[string]any{"accountIds": []string{uid}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.server+"/api/rate-limits/quota-progress", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("shift quota api http %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	var payload struct {
		Accounts []struct {
			AccountID string            `json:"accountId"`
			OK        bool              `json:"ok"`
			Error     string            `json:"error"`
			Models    []shiftQuotaModel `json:"models"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	for _, a := range payload.Accounts {
		if a.OK {
			return a.Models, nil
		}
		if a.Error != "" {
			return nil, fmt.Errorf("%s", a.Error)
		}
	}
	return nil, fmt.Errorf("shift quota api: no account entry")
}

// selfProgress 面板自采：直连官方只读额度进度。请求头与 Shift build_auth_headers
// 同构（Bearer + X-User-Id/X-Domain）+ X-Client-Platform: web + Origin/Referer。
func (f *shiftQuotaFetcher) selfProgress(ctx context.Context, uid, accessToken, apiBase string) ([]shiftQuotaModel, error) {
	f.inflight <- struct{}{}
	defer func() { <-f.inflight }()
	client := &http.Client{Timeout: quotaSelfTimeout}
	body, _ := json.Marshal(map[string]any{"models": builtinQuotaModels()})
	url := strings.TrimRight(apiBase, "/") + "/v2/chat/rate-limit/progress"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("X-User-Id", uid)
	req.Header.Set("X-Client-Platform", "web")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Content-Type", "application/json")
	origin := strings.TrimRight(apiBase, "/")
	req.Header.Set("Origin", origin)
	req.Header.Set("Referer", origin+"/")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return nil, fmt.Errorf("access token unavailable (http %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("quota api http %d: %.120s", resp.StatusCode, string(raw))
	}
	models, err := parseQuotaProgress(raw)
	if err != nil {
		return nil, err
	}
	return models, nil
}

// parseQuotaProgress 解析官方进度响应：{"code":0,"data":{"models":[…]}}；
// reset_at 是秒（浮点），remaining 按 normal = 100-percent、其余 0 折算（与 Shift 一致）。
func parseQuotaProgress(raw []byte) ([]shiftQuotaModel, error) {
	var payload struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Models []struct {
				Model   string      `json:"model"`
				Status  string      `json:"status"`
				Percent json.Number `json:"percent"`
				ResetAt json.Number `json:"reset_at"`
			} `json:"models"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	if payload.Code != 0 {
		return nil, fmt.Errorf("quota api code=%d: %s", payload.Code, payload.Msg)
	}
	out := make([]shiftQuotaModel, 0, len(payload.Data.Models))
	for _, m := range payload.Data.Models {
		if m.Model == "" {
			continue
		}
		percent, _ := m.Percent.Int64()
		status := m.Status
		remaining := 100 - int(percent)
		if remaining < 0 {
			remaining = 0
		}
		if status != "normal" {
			remaining = 0
		}
		resetSec, _ := m.ResetAt.Float64()
		var resetAt int64
		if resetSec > 0 {
			resetAt = int64(resetSec * 1000)
		}
		out = append(out, shiftQuotaModel{
			Model:            m.Model,
			Status:           status,
			Percent:          int(percent),
			RemainingPercent: remaining,
			ResetAt:          resetAt,
			Limited:          remaining <= 0,
		})
	}
	return out, nil
}

// builtinQuotaModels 内置候选模型（Shift 同清单）：接口只返回其中开通了免费额度的
// 模型，未知 ID 被忽略，因此多带几个候选没有副作用。
func builtinQuotaModels() []string {
	return []string{
		"hy4.1-flash",
		"deepseek-v4.1-flash",
		"glm-5.3-flash",
		"kimi-k3.2-flash",
		"minimax-m4",
		"hy4.1flashctrl",
		"hy4flash-exp",
	}
}

// quotaModelSummary 生成 tooltip 行：`模型 剩余 X% · MM-DD HH:mm 重置`。
// 与 Shift quotaTooltipText 同口径：只有剩余 0% 且恢复时刻在未来才写重置时间。
func quotaModelSummary(m shiftQuotaModel, now time.Time) string {
	line := fmt.Sprintf("%s 剩余 %d%%", m.Model, m.RemainingPercent)
	if m.RemainingPercent <= 0 && m.ResetAt > 0 && time.UnixMilli(m.ResetAt).After(now) {
		line += " · " + time.UnixMilli(m.ResetAt).Format("01-02 15:04") + " 重置"
	}
	return line
}

// quotaModelsJSONNumber 兼容整型 percent 的辅助（json.Number 已覆盖；保留给测试用）。
func quotaModelsJSONNumber(v int) json.Number { return json.Number(strconv.Itoa(v)) }

// startShiftQuotaLoop 启动额度双源 + hook 自采的后台循环。
//
// 节奏：60s 一轮（与 Shift 扫描同口径）；每轮：
//  1. hook 扫描（只读本地事件文件，秒级成本）；
//  2. 对展示表里的 uid 逐个拉额度（Shift 在线 → Shift API；离线 → 面板自采）。
//
// quota_source=off 时整体不启动（newShiftQuotaFetcher 返回 nil，hook 扫描也不需要——
// off 表示用户不要自采，文件快照与网关自身限流照旧）。
func startShiftQuotaLoop(cfg *Config, dr *shiftDisplayReader) {
	f := newShiftQuotaFetcher(cfg)
	hook := newShiftHookScanner(cfg)
	if f == nil && hook == nil {
		return
	}
	switch cfg.Pool.ShiftBorrow.QuotaSource {
	case "shift":
		// shift-only：Shift 离线时不自采，hook 扫描没有展示出口，跳过。
		hook = nil
	}
	if hook != nil {
		if _, err := os.Stat(hook.eventsPath); err == nil {
			log.Printf("Shift hook 自采已启用：Shift 离线时由面板消费 hook-events（只读 %s）", hook.eventsPath)
		}
	}
	if f != nil {
		log.Printf("Shift 额度双源已启用：quota_source=%s（auto=Shift 在线优先，离线面板自采；只读官方额度进度）", cfg.Pool.ShiftBorrow.QuotaSource)
	}
	stopHook := hook.Start()
	go func() {
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		defer stopHook()
		refresh := func() {
			if f == nil {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			online := f.probeOnline(ctx)
			for _, uid := range dr.UIDs() {
				token, apiBase := shiftSelfQuotaTarget(cfg, uid)
				models, source, ok := f.Progress(ctx, uid, token, apiBase)
				if ok {
					dr.SetQuotaSnapshot(uid, models, source)
				}
			}
			_ = online
		}
		refresh()
		for range ticker.C {
			refresh()
		}
	}()
}

// shiftSelfQuotaTarget 返回 uid 自采所需的 AT 与官方 API 基址。
// 只读 Shift 账号库（借用语义：不碰 refresh token）；面板池内自有凭据号不参与自采。
func shiftSelfQuotaTarget(cfg *Config, uid string) (string, string) {
	if uid == "" {
		return "", ""
	}
	rows, err, _ := shiftBorrowAccountsCache(cfg)
	if err != nil {
		return "", ""
	}
	row, ok := rows[uid]
	if !ok || row.AccessToken == "" || row.NeedsRelogin || row.tokenExpired(time.Now()) {
		return "", ""
	}
	return row.AccessToken, shiftAPIBase(row)
}

// shiftAPIBase 按账号域返回官方 API 基址（Shift 同值）。
func shiftAPIBase(row shiftAccountRow) string {
	if strings.EqualFold(row.Variant, "global") || strings.EqualFold(row.Variant, "ai") ||
		strings.Contains(strings.ToLower(row.Domain), "workbuddy.ai") {
		return "https://www.workbuddy.ai"
	}
	return "https://www.codebuddy.cn"
}

// shiftSelfAccountsCache 账号库的轻量 stat 指纹缓存（自采路径专用；
// 与 shiftBorrower.readAccounts 互不影响，避免为展示层引入对借用器实例的依赖）。
var (
	shiftSelfAccMu   sync.Mutex
	shiftSelfAccSig  string
	shiftSelfAccRows map[string]shiftAccountRow
	shiftSelfAccErr  error
)

func shiftBorrowAccountsCache(cfg *Config) (map[string]shiftAccountRow, error, bool) {
	path := strings.TrimSpace(cfg.Pool.ShiftBorrow.AccountsFile)
	if path == "" {
		dir := strings.TrimSpace(cfg.Pool.ShiftBorrow.ShiftDir)
		if dir == "" {
			dir = resolveShiftDir(cfg) // 兼容：借用策略未单独配目录时沿用 owner 闸门目录
		}
		path = filepath.Join(dir, "accounts.json")
	}
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err, false
	}
	sig := strconv.FormatInt(fi.ModTime().UnixNano(), 10) + ":" + strconv.FormatInt(fi.Size(), 10)
	shiftSelfAccMu.Lock()
	defer shiftSelfAccMu.Unlock()
	if sig == shiftSelfAccSig && shiftSelfAccRows != nil {
		return shiftSelfAccRows, shiftSelfAccErr, false
	}
	rows, _, err := loadShiftAccountsOrdered(path)
	shiftSelfAccSig, shiftSelfAccRows, shiftSelfAccErr = sig, rows, err
	return rows, err, true
}
