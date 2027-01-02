package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// hook fixture：真实形态的最小复刻（workbuddy-cn transcript 前缀 + 429 文案 + UUIDv7）。
// hookUUIDFor 按给定时刻生成合法 UUIDv7（version=7 / variant=0b10），
// 前 12 hex = 毫秒时刻：真实事件的 requestId 时刻总是贴近「现在」，
// 硬编码 2024 年的旧 UUID 会被 48h 保留窗正确过滤（曾让首轮测试误红）。
func hookUUIDFor(now time.Time) string {
	ms := now.UnixMilli()
	hex := strconv.FormatInt(ms, 16)
	for len(hex) < 12 {
		hex = "0" + hex
	}
	hex = hex[:12] // version=7 在第 13 位（index 12），variant 在 index16 高两位=10
	full := hex + "7e219c003b6d9f1a2c3d"
	for len(full) < 32 {
		full += "0"
	}
	full = full[:32]
	u := []rune(full)
	return string(u[0:8]) + "-" + string(u[8:12]) + "-" + string(u[12:16]) + "-" + string(u[16:20]) + "-" + string(u[20:32])
}

func hookRequestIDFor(now time.Time) string { return strings.ReplaceAll(hookUUIDFor(now), "-", "") }

func hookFixtureLine(now time.Time, transcriptPath, model string) string {
	// reset 文案声明的是「UTC+8 墙钟」：必须按东八区取墙钟再 +2h，
	// 否则 UTC 机器上解析出的绝对时刻会差 8 小时（首轮 CI 红叉根因）。
	cst := time.FixedZone("CST", 8*3600)
	reset := now.In(cst).Add(2 * time.Hour).Format("2006-01-02 15:04:05")
	requestID := hookRequestIDFor(now)
	uuid := hookUUIDFor(now)
	msg := "deepseek-v4.1-flash 超出频率限制，将在 " + reset + " UTC+8 重置，请稍后再试。继续使用。 (" + requestID + "/" + uuid + ")"
	return `{"transcriptPath":"` + transcriptPath + `","sessionId":"s1","model":"` + model + `","lastAssistantMessage":` + strconv.Quote(msg) + `}`
}

func hookTestScanner(t *testing.T, events string, authCN, authAI string) (*shiftHookScanner, string) {
	t.Helper()
	cfg := &Config{}
	cfg.Pool.ShiftBorrow.Enabled = true
	dir := t.TempDir()
	cfg.Pool.ShiftBorrow.ShiftDir = dir
	cfg.StateFile = filepath.Join(dir, "state.json")
	if err := os.WriteFile(filepath.Join(dir, "hook-events.jsonl"), []byte(events), 0o600); err != nil {
		t.Fatal(err)
	}
	authDir := filepath.Join(dir, "auth")
	if err := os.MkdirAll(authDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cnPath := filepath.Join(authDir, "workbuddy-desktop.info")
	aiPath := filepath.Join(authDir, "workbuddy-desktop-ai.info")
	if err := os.WriteFile(cnPath, []byte(authCN), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(aiPath, []byte(authAI), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newShiftHookScanner(cfg)
	if s == nil {
		t.Fatal("scanner nil")
	}
	s.sources = []hookAuthSource{{variant: "cn", path: cnPath}, {variant: "ai", path: aiPath}}
	return s, dir
}

// SH-01 正常事件：归因 cn uid、hitCount 合并、offset 持久化不重放。
func TestHookScannerIngestAndPersist(t *testing.T) {
	now := time.Now()
	line1 := hookFixtureLine(now, "/Users/x/.workbuddy/projects/p/s1.jsonl", "deepseek-v4.1-flash")
	// 同一次 429 的重放：同 uid+model+resetAt 重复入账 → hitCount 累加（Shift 同口径）。
	line2 := line1
	s, _ := hookTestScanner(t, line1+"\n"+line2+"\n",
		`{"account":{"uid":"uid-cn"}}`, `{"uid":"uid-ai"}`)
	s.scanOnce()
	rows := s.Snapshot("uid-cn")
	if len(rows) != 1 {
		t.Fatalf("rows=%d want 1: %+v", len(rows), rows)
	}
	if !strings.HasPrefix(rows[0].Reason, "来自 WorkBuddy · 命中 2 次") {
		t.Fatalf("reason=%q", rows[0].Reason)
	}
	if rows[0].ResetAt.Before(now.Add(time.Hour)) {
		t.Fatalf("resetAt=%v want ~now+2h", rows[0].ResetAt)
	}
	// offset 已持久化：重启（新实例）不重放，条目仍在。
	s3, _ := hookTestScanner(t, line1+"\n"+line2+"\n",
		`{"account":{"uid":"uid-cn"}}`, `{"uid":"uid-ai"}`)
	// 用同一 state 文件重放：先复制原 state
	statePath := s.statePath
	rawState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("state persisted: %v", err)
	}
	if err := os.WriteFile(s3.statePath, rawState, 0o600); err != nil {
		t.Fatal(err)
	}
	s3.state.Offset = 0
	if err := json.Unmarshal(rawState, &s3.state); err != nil {
		t.Fatal(err)
	}
	s3.scanOnce()
	rows3 := s3.Snapshot("uid-cn")
	if len(rows3) != 1 || !strings.Contains(rows3[0].Reason, "命中 2 次") {
		t.Fatalf("replay must merge, got %+v", rows3)
	}
}

// SH-02 结构闸门：引用句（长文/中段标记）与缺 requestId 的事件一律丢弃。
func TestHookScannerRejectsInvalid(t *testing.T) {
	now := time.Now()
	requestID := hookRequestIDFor(now)
	uuid := hookUUIDFor(now)
	reset := now.Add(2 * time.Hour).Format("2006-01-02 15:04:05")
	long := "讨论：" + strings.Repeat("背景", 300) + " deepseek-v4.1-flash 超出频率限制，将在 " + reset + " UTC+8 重置。 (" + requestID + "/" + uuid + ")"
	noReq := "deepseek-v4.1-flash 超出频率限制，将在 " + reset + " UTC+8 重置。"
	events := strings.Join([]string{
		`{"transcriptPath":"/Users/x/.workbuddy/projects/p/s.jsonl","model":"m","lastAssistantMessage":` + strconv.Quote(long) + `}`,
		`{"transcriptPath":"/Users/x/.workbuddy/projects/p/s.jsonl","model":"m","lastAssistantMessage":` + strconv.Quote(noReq) + `}`,
	}, "\n") + "\n"
	s, _ := hookTestScanner(t, events, `{"account":{"uid":"uid-cn"}}`, `{}`)
	s.scanOnce()
	if rows := s.Snapshot("uid-cn"); len(rows) != 0 {
		t.Fatalf("invalid events leaked: %+v", rows)
	}
}

// SH-03 归因边界：CLI 事件丢弃；AI 前缀归因 ai uid；登录态缺 uid 丢弃。
func TestHookScannerAttributionBoundaries(t *testing.T) {
	now := time.Now()
	cli := hookFixtureLine(now, "/Users/x/.codebuddy/projects/p/s.jsonl", "m")
	ai := hookFixtureLine(now, "/Users/x/.workbuddy-ai/projects/p/s.jsonl", "m2")
	plain := hookFixtureLine(now, "/Users/x/other/projects/s.jsonl", "m3")
	s, _ := hookTestScanner(t, cli+"\n"+ai+"\n"+plain+"\n", `{"account":{"uid":"uid-cn"}}`, `{"uid":"uid-ai"}`)
	s.scanOnce()
	if rows := s.Snapshot("uid-cn"); len(rows) != 0 {
		t.Fatalf("cli/unknown events must drop, got %+v", rows)
	}
	if rows := s.Snapshot("uid-ai"); len(rows) != 1 || rows[0].Model != "m2" {
		t.Fatalf("ai rows=%+v", rows)
	}
}

// SH-04 resetAt 三形态：绝对时刻 / ISO8601 / retryAfterMs。
func TestHookParseResetAtForms(t *testing.T) {
	base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.FixedZone("CST", 8*3600)).UnixMilli()
	abs := hookParseResetAt("超出频率限制，将在 2027-01-02 14:00:00 UTC+8 重置。", base)
	want := time.Date(2027, 1, 2, 14, 0, 0, 0, time.FixedZone("CST", 8*3600)).UnixMilli()
	if abs != want {
		t.Fatalf("abs=%d want %d", abs, want)
	}
	iso := hookParseResetAt("usage limit, resets at 2027-01-02T06:00:00Z.", base)
	if iso != want {
		t.Fatalf("iso=%d want %d", iso, want)
	}
	rel, ok := hookParseRetryAfterMs(`{"code":"RATE_LIMITED","retryAfterMs":3600000}`)
	if !ok || rel != 3600000 {
		t.Fatalf("retryAfterMs=%d ok=%v", rel, ok)
	}
	if got := hookParseResetAt(`no marker but retryAfterMs=3600000 in body`, base); got != base+3600000 {
		t.Fatalf("fallback=%d want %d", got, base+3600000)
	}
}

// SH-05 来源标签映射复用（quota-api 等与 P1 一致）。
func TestHookSnapshotReasonUsesShiftLabels(t *testing.T) {
	if !strings.HasPrefix(shiftRateReason("workbuddy-ai", 1, 0), "来自 WorkBuddy 国际版") {
		t.Fatal("label drift")
	}
}
