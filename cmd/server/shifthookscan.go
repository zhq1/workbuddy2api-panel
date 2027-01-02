// shifthookscan.go Shift 离线时限流事件的「面板自采」（P2）。
//
// Shift 0.10.21+ 的限流归因链是：客户端 hook 往 ~/.workbuddy-shift/hook-events.jsonl
// 追加 payload 行 → Shift 进程按 offset 消费并归因落盘 rate_limit_state.json。
// Shift 进程关闭时 hook 仍会写事件文件，但没有消费方 ⇒ 面板自己接手这一段：
//
//   - 只消费 hook-events.jsonl 的增量（字节偏移持久化，重启不重放）；
//   - 结构闸门与 Shift 同口径（ISS-12）：短消息 + 限额句在开头 + requestId(UUIDv7)
//     能解出 429 请求时刻；三缺一整条丢弃（宁可少显示，不显示引用假条目）；
//   - resetAt = 文本绝对时刻 → ISO8601 → retryAfterMs（三形态与 Shift 一致）；
//   - 归因：WorkBuddy CN/AI 读登录态文件 uid（与 Shift 同判据）；CodeBuddy CLI
//     的进程级归因依赖 ~/.codebuddy 会话库与轮换状态，面板不复刻——CLI 事件
//     无法自证归属时整条丢弃，绝不按「当前账号」猜。
//
// 只读事件文件与客户端登录态文件；不写 ~/.workbuddy-shift，不发上游请求。
package main

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
	"github.com/misakano7545/workbuddy2api-panel/internal/safefile"
)

const (
	hookScanInterval  = 60 * time.Second // Shift 同口径：1 分钟
	hookCompactBytes  = 1 << 20          // Shift 同口径：消费到 1MiB 提示轮转（只记日志，不替 Shift 删文件）
	hookEntryTTL      = 48 * time.Hour   // 台账保留窗：超时条目从展示里消失（state 文件由过期判定兜底）
	hookAuthCacheTTL  = 60 * time.Second
	hookMaxLineBytes  = 256 << 10
	quotaMsgMaxChars  = 400
	quotaMarkerMaxIdx = 120
)

// hookQuotaEntry 面板自采台账条目（归因到 uid，供展示层合并）。
type hookQuotaEntry struct {
	UID       string `json:"uid"`
	Model     string `json:"model"`
	ResetAt   int64  `json:"reset_at"` // 毫秒
	RequestAt int64  `json:"request_at"`
	HitCount  int    `json:"hit_count"`
	Source    string `json:"source"` // workbuddy-cn / workbuddy-ai
}

// hookScanState 落盘形态：偏移 + 有效条目。
type hookScanState struct {
	Offset  int64            `json:"offset"`
	Entries []hookQuotaEntry `json:"entries"`
}

// hookQuotaMarkers 限额句标记（与 Shift QUOTA_MARKERS 同清单）。
var hookQuotaMarkers = []string{
	"超出频率限制",
	"usage exceeds frequency limit",
	"使用频率限制",
	"请求过于频繁",
	"请求频率受限",
	"频率受限",
	"rate limit exceeded",
	"too many requests",
	"retryAfterMs",
	"retry_after_ms",
}

var hookResetMarkers = []string{"将在 ", "will reset at ", "resets at ", "reset at "}

var hookRequestIDRe = regexp.MustCompile(`\(([0-9a-f]{32})/[0-9a-f-]{36}\)`)

// hookAuthSource 登录态文件 → 来源与 uid 提供器。
type hookAuthSource struct {
	variant string // cn / ai
	path    string
}

func defaultHookAuthSources() []hookAuthSource {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	return []hookAuthSource{
		{variant: "cn", path: filepath.Join(home, ".workbuddy", "auth", "workbuddy-desktop.info")},
		{variant: "ai", path: filepath.Join(home, ".workbuddy", "auth", "workbuddy-desktop-ai.info")},
	}
}

// authFileUID 读取登录态文件 uid（account.uid，兼容根节点 uid；Shift 同判据）。
func authFileUID(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var root struct {
		Account struct {
			UID string `json:"uid"`
		} `json:"account"`
		UID string `json:"uid"`
	}
	if json.Unmarshal(raw, &root) != nil {
		return ""
	}
	uid := strings.TrimSpace(root.Account.UID)
	if uid == "" {
		uid = strings.TrimSpace(root.UID)
	}
	return uid
}

// shiftHookScanner 事件增量消费者。Start 后台轮询；Snapshot 供展示层合并。
type shiftHookScanner struct {
	eventsPath string
	statePath  string
	sources    []hookAuthSource

	mu        sync.Mutex
	state     hookScanState
	authUIDs  map[string]hookAuthUID // path → uid 缓存
	authAt    time.Time
	lastTrunc bool
	now       func() time.Time
}

type hookAuthUID struct {
	uid     string
	variant string
}

func newShiftHookScanner(cfg *Config) *shiftHookScanner {
	if cfg == nil || !cfg.Pool.ShiftBorrow.Enabled {
		return nil
	}
	dir := strings.TrimSpace(cfg.Pool.ShiftBorrow.ShiftDir)
	if dir == "" {
		dir = resolveShiftDir(cfg)
	}
	if dir == "" {
		return nil
	}
	return &shiftHookScanner{
		eventsPath: filepath.Join(dir, "hook-events.jsonl"),
		statePath:  stateSibling(cfg.StateFile, "shift_hook_scan.json"),
		sources:    defaultHookAuthSources(),
		authUIDs:   map[string]hookAuthUID{},
		now:        time.Now,
	}
}

// Start 启动后台轮询；返回停止函数（幂等安全重复调用）。
func (s *shiftHookScanner) Start() func() {
	if s == nil {
		return func() {}
	}
	stop := make(chan struct{})
	var once sync.Once
	go func() {
		s.scanOnce() // 启动先扫一轮，离线场景立刻有数据
		t := time.NewTicker(hookScanInterval)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				s.scanOnce()
			}
		}
	}()
	return func() { once.Do(func() { close(stop) }) }
}

// Snapshot 返回 uid 的自采限流行（未过期；含合并去重）。
func (s *shiftHookScanner) Snapshot(uid string) []pool.RateLimitedModel {
	if s == nil || uid == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	byModel := map[string]hookQuotaEntry{}
	for _, e := range s.state.Entries {
		if e.UID != uid || e.ResetAt <= now.UnixMilli() {
			continue
		}
		if prev, ok := byModel[e.Model]; !ok || e.ResetAt > prev.ResetAt {
			byModel[e.Model] = e
		}
	}
	if len(byModel) == 0 {
		return nil
	}
	rows := make([]pool.RateLimitedModel, 0, len(byModel))
	for _, e := range byModel {
		reset := time.UnixMilli(e.ResetAt)
		rows = append(rows, pool.RateLimitedModel{
			Model:   e.Model,
			Kind:    "rate_limit",
			Until:   reset,
			ResetAt: reset,
			Reason:  shiftRateReason(e.Source, e.HitCount, e.RequestAt),
		})
	}
	// 排序交给展示层统一做；这里保持插入序即可。
	return rows
}

// scanOnce 消费一轮增量；任何失败静默（下一轮重试），错误只打节流日志。
func (s *shiftHookScanner) scanOnce() {
	s.mu.Lock()
	state := s.state
	s.mu.Unlock()

	raw, err := os.ReadFile(s.eventsPath)
	if err != nil {
		return // 文件不存在 = hook 未接入或无事件；静默
	}
	if int64(len(raw)) < state.Offset {
		// 文件被截断/替换：从头再来，重复条目按 (uid,model,resetAt) 合并吞掉。
		state.Offset = 0
		s.setTruncated()
	}
	if int64(len(raw)) == state.Offset {
		s.persistIfChanged(state)
		return
	}
	lines, consumed := hookCompleteLines(raw[state.Offset:])
	if consumed == 0 {
		return // 末尾是半行，留给下一轮
	}
	now := s.now()
	changed := false
	for _, line := range lines {
		entry, ok := s.parseHookLine(line, now)
		if !ok {
			continue
		}
		hookMergeEntry(&state.Entries, entry)
		changed = true
	}
	state.Offset += consumed
	s.expireEntries(&state, now)
	if changed || s.tookTruncated() {
		s.persistIfChanged(state)
		return
	}
	s.persistIfChanged(state)
}

// hookCompleteLines 只取完整行（最后一个 \n 为止）；BOM 只剥一次（Windows UTF8 首行）。
func hookCompleteLines(b []byte) ([]string, int64) {
	idx := -1
	for i := len(b) - 1; i >= 0; i-- {
		if b[i] == '\n' {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, 0
	}
	text := string(b[:idx])
	// Windows PowerShell 写首行 BOM（EF BB BF）：剥一次，否则首条事件 JSON 解析必失败。
	text = strings.TrimPrefix(text, "\uFEFF")
	out := make([]string, 0, 8)
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && len(line) <= hookMaxLineBytes {
			out = append(out, line)
		}
	}
	return out, int64(idx + 1)
}

// parseHookLine 单行 → 台账条目。证据不足整条丢弃（与 Shift 同口径）。
func (s *shiftHookScanner) parseHookLine(line string, now time.Time) (hookQuotaEntry, bool) {
	var payload struct {
		TranscriptPath       string `json:"transcriptPath"`
		SessionID            string `json:"sessionId"`
		Model                string `json:"model"`
		LastAssistantMessage string `json:"lastAssistantMessage"`
	}
	if json.Unmarshal([]byte(line), &payload) != nil {
		return hookQuotaEntry{}, false
	}
	msg := payload.LastAssistantMessage
	if msg == "" || len([]rune(msg)) > quotaMsgMaxChars {
		return hookQuotaEntry{}, false
	}
	// 限额句必须在开头附近：中段出现是「引用」，不是真实 429。
	idx := hookQuotaMarkerIndex(msg)
	if idx < 0 || idx > quotaMarkerMaxIdx {
		return hookQuotaEntry{}, false
	}
	requestAt := hookRequestTimeOf(msg)
	if requestAt <= 0 || requestAt > now.UnixMilli() {
		return hookQuotaEntry{}, false
	}
	resetAt := hookParseResetAt(msg, requestAt)
	if resetAt <= now.UnixMilli() {
		return hookQuotaEntry{}, false
	}
	variant, ok := hookSourceOf(payload.TranscriptPath)
	if !ok {
		return hookQuotaEntry{}, false // CLI：面板不复刻进程级归因，整条丢弃
	}
	authVariant := variant
	switch variant {
	case "workbuddy-cn":
		authVariant = "cn"
	case "workbuddy-ai":
		authVariant = "ai"
	}
	uid := s.currentUID(authVariant)
	if uid == "" {
		return hookQuotaEntry{}, false // 登录态文件读不到 uid：不猜
	}
	model := strings.TrimSpace(payload.Model)
	if model == "" {
		model = hookModelOf(msg)
	}
	if model == "" {
		return hookQuotaEntry{}, false
	}
	return hookQuotaEntry{
		UID:       uid,
		Model:     model,
		ResetAt:   resetAt,
		RequestAt: requestAt,
		HitCount:  1,
		Source:    variant,
	}, true
}

// hookQuotaMarkerIndex 最早命中的限额标记（ASCII 大小写不敏感；返回 rune 索引）。
func hookQuotaMarkerIndex(line string) int {
	lower := strings.ToLower(line)
	best := -1
	for _, marker := range hookQuotaMarkers {
		var at int
		if isASCII(marker) {
			at = strings.Index(lower, strings.ToLower(marker))
		} else {
			at = strings.Index(line, marker)
		}
		if at < 0 {
			continue
		}
		if best < 0 || at < best {
			best = at
		}
	}
	if best < 0 {
		return -1
	}
	return len([]rune(line[:best]))
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] > 0x7f {
			return false
		}
	}
	return true
}

// hookRequestTimeOf 从文案尾部 requestId（UUIDv7 前 12 hex = 毫秒）解出 429 请求时刻。
// 与 Shift 同判据：32 hex + version=7 + variant=0b10 + 时刻 ≥ 2024-01-01。
func hookRequestTimeOf(message string) int64 {
	m := hookRequestIDRe.FindStringSubmatch(message)
	if m == nil {
		return 0
	}
	hex := m[1]
	if hex[12] != '7' {
		return 0
	}
	variantNibble, err := strconvParseHexNibble(hex[16])
	if err != nil || variantNibble>>2 != 0b10 {
		return 0
	}
	at, ok := parseHexMillis(hex[:12])
	if !ok || at < 1_704_067_200_000 {
		return 0
	}
	return at
}

// hookParseResetAt 三形态：文本绝对时刻 → ISO8601 → retryAfterMs（Shift 同序）。
func hookParseResetAt(line string, baseMs int64) int64 {
	if at := hookParseResetText(line); at > 0 {
		return at
	}
	if at := hookParseResetISO(line); at > 0 {
		return at
	}
	if ms, ok := hookParseRetryAfterMs(line); ok && ms >= 0 {
		return baseMs + ms
	}
	return 0
}

// hookParseResetText 解析 `将在 2026-09-17 17:59:27 UTC+8 重置` 形态。
func hookParseResetText(line string) int64 {
	for _, marker := range hookResetMarkers {
		at := strings.Index(line, marker)
		if at < 0 {
			continue
		}
		rest := line[at+len(marker):]
		naive, ok := hookParseDateTimePrefix(rest)
		if !ok {
			continue
		}
		offsetSec, ok := hookParseUTCOffset(rest)
		if !ok {
			continue
		}
		loc := time.FixedZone("", offsetSec)
		t, err := time.ParseInLocation("2006-01-02 15:04:05", naive, loc)
		if err != nil {
			continue
		}
		return t.UnixMilli()
	}
	return 0
}

var hookDateTimeRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}`)

func hookParseDateTimePrefix(text string) (string, bool) {
	m := hookDateTimeRe.FindString(text)
	if m == "" {
		return "", false
	}
	return m, true
}

// hookParseUTCOffset 解析 `UTC±H[:MM]` → 秒偏移。
func hookParseUTCOffset(text string) (int, bool) {
	at := strings.Index(text, "UTC")
	if at < 0 {
		return 0, false
	}
	rest := text[at+3:]
	if rest == "" {
		return 0, false
	}
	sign := 1
	switch rest[0] {
	case '+':
	case '-':
		sign = -1
	default:
		return 0, false
	}
	digits := make([]byte, 0, 5)
	for _, c := range rest[1:] {
		if c >= '0' && c <= '9' || c == ':' {
			digits = append(digits, byte(c))
			continue
		}
		break
	}
	ds := string(digits)
	var hours, minutes int
	if h, m, ok := strings.Cut(ds, ":"); ok {
		hours = atoiSafe(h)
		minutes = atoiSafe(m)
	} else {
		switch len(ds) {
		case 1, 2:
			hours = atoiSafe(ds)
		case 4:
			hours = atoiSafe(ds[:2])
			minutes = atoiSafe(ds[2:])
		default:
			return 0, false
		}
	}
	if minutes < 0 || minutes > 59 || hours < 0 || hours > 14 {
		return 0, false
	}
	return sign * (hours*3600 + minutes*60), true
}

// hookParseResetISO 解析 `resets at 2026-09-14T10:59:21Z` / `+08:00`。
func hookParseResetISO(line string) int64 {
	for _, marker := range hookResetMarkers {
		at := strings.Index(line, marker)
		if at < 0 {
			continue
		}
		rest := strings.TrimLeft(line[at+len(marker):], " ")
		end := len(rest)
		for i, c := range rest {
			if c == ' ' || c == ',' || c == '}' || c == ')' {
				end = i
				break
			}
		}
		token := strings.Trim(rest[:end], "\".;")
		t, err := time.Parse(time.RFC3339, token)
		if err == nil {
			return t.UnixMilli()
		}
	}
	return 0
}

// hookParseRetryAfterMs 结构化相对时长（毫秒，≤30 天）。
func hookParseRetryAfterMs(line string) (int64, bool) {
	const maxMs = int64(30 * 24 * 3600 * 1000)
	lower := strings.ToLower(line)
	for _, key := range []string{"retryafterms", "retry_after_ms"} {
		search := 0
		for {
			at := strings.Index(lower[search:], key)
			if at < 0 {
				break
			}
			at += search
			search = at + len(key)
			if at > 0 {
				prev := line[at-1]
				if prev >= 'a' && prev <= 'z' || prev >= 'A' && prev <= 'Z' || prev >= '0' && prev <= '9' || prev == '_' {
					continue
				}
			}
			rest := strings.TrimLeft(line[at+len(key):], " ")
			rest = strings.TrimPrefix(rest, "\"")
			rest = strings.TrimLeft(rest, " ")
			rest = strings.TrimPrefix(rest, ":")
			rest = strings.TrimPrefix(rest, "=")
			rest = strings.TrimLeft(rest, " ")
			end := 0
			for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
				end++
			}
			if end == 0 {
				continue
			}
			v, ok := atoi64Safe(rest[:end])
			if !ok || v > maxMs {
				continue
			}
			return v, true
		}
	}
	return 0, false
}

// hookModelOf 限额行自带的模型：`"modelId":"…"` / `"model":"…"` / `modelId=…` / `model=…`。
func hookModelOf(line string) string {
	for _, key := range []string{`"modelId":"`, `"model":"`, `modelId=`, `model=`} {
		at := strings.Index(line, key)
		if at < 0 {
			continue
		}
		rest := line[at+len(key):]
		end := 0
		quote := strings.HasPrefix(rest, "\"")
		if quote {
			rest = rest[1:]
			if closeAt := strings.Index(rest, "\""); closeAt >= 0 {
				return rest[:closeAt]
			}
			return ""
		}
		for end < len(rest) {
			c := rest[end]
			if c == ',' || c == ' ' || c == '}' || c == ')' || c == ';' || c == '"' {
				break
			}
			end++
		}
		if end > 0 {
			return rest[:end]
		}
	}
	return ""
}

// hookSourceOf transcript 路径前缀 → 客户端来源（与 Shift source_of 同判据）。
// CLI 返回 false：面板不复刻其进程级归因。
func hookSourceOf(transcriptPath string) (string, bool) {
	p := filepath.ToSlash(transcriptPath)
	switch {
	case strings.Contains(p, "/.codebuddy/projects/"):
		return "", false
	case strings.Contains(p, "/.workbuddy-ai/projects/"), strings.Contains(p, "/.workbuddy-ai\\projects\\"):
		return "workbuddy-ai", true
	case strings.Contains(p, "/.workbuddy/projects/"):
		return "workbuddy-cn", true
	default:
		return "", false
	}
}

// currentUID 读登录态文件当前 uid（60s 缓存）。
func (s *shiftHookScanner) currentUID(variant string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.now().Sub(s.authAt) < hookAuthCacheTTL && s.authAt != (time.Time{}) {
		for _, src := range s.sources {
			if src.variant == variant {
				return s.authUIDs[src.path].uid
			}
		}
		return ""
	}
	changed := false
	for _, src := range s.sources {
		uid := authFileUID(src.path)
		prev := s.authUIDs[src.path]
		if prev.uid != uid || prev.variant != src.variant {
			s.authUIDs[src.path] = hookAuthUID{uid: uid, variant: src.variant}
			changed = true
		}
	}
	if changed || s.authAt == (time.Time{}) {
		s.authAt = s.now()
	}
	for _, src := range s.sources {
		if src.variant == variant {
			return s.authUIDs[src.path].uid
		}
	}
	return ""
}

// hookMergeEntry 同一次事件（同 uid+model+resetAt）合并：命中累加、首见取早、请求取早。
func hookMergeEntry(events *[]hookQuotaEntry, entry hookQuotaEntry) {
	for i := range *events {
		e := &(*events)[i]
		if e.UID == entry.UID && e.Model == entry.Model && e.ResetAt == entry.ResetAt {
			e.HitCount += entry.HitCount
			if entry.RequestAt > 0 && (e.RequestAt == 0 || entry.RequestAt < e.RequestAt) {
				e.RequestAt = entry.RequestAt
			}
			return
		}
	}
	// 同 uid+model 已有更晚 resetAt 的在挂条目：本次事件属于旧窗口，丢弃（与展示合并口径一致）。
	for i := range *events {
		e := &(*events)[i]
		if e.UID == entry.UID && e.Model == entry.Model && e.ResetAt > entry.ResetAt {
			return
		}
	}
	*events = append(*events, entry)
}

// expireEntries 清掉超过保留窗/已过恢复时刻的条目。
func (s *shiftHookScanner) expireEntries(state *hookScanState, now time.Time) {
	nowMs := now.UnixMilli()
	kept := state.Entries[:0]
	for _, e := range state.Entries {
		if e.ResetAt > nowMs && nowMs-e.RequestAt <= int64(hookEntryTTL/time.Millisecond) {
			kept = append(kept, e)
		}
	}
	state.Entries = kept
}

func (s *shiftHookScanner) persistIfChanged(state hookScanState) {
	s.mu.Lock()
	prev := s.state
	s.state = state
	s.mu.Unlock()
	if prev.Offset == state.Offset && len(prev.Entries) == len(state.Entries) && !s.tookTruncated() {
		return
	}
	if raw, err := json.Marshal(state); err == nil {
		if err := safefile.Write(s.statePath, raw, 0o600); err != nil && !isNotExist(err) {
			log.Printf("WARN: Shift hook 自采状态落盘失败（只读跳过）: %v", err)
		}
	}
}

func (s *shiftHookScanner) setTruncated() {
	s.mu.Lock()
	s.lastTrunc = true
	s.mu.Unlock()
}

func (s *shiftHookScanner) tookTruncated() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.lastTrunc
	s.lastTrunc = false
	return v
}

func isNotExist(err error) bool { return os.IsNotExist(err) }

// atoiSafe / atoi64Safe 小工具（避免为了两个数字引 strconv 别名）。
func atoiSafe(s string) int {
	v, ok := atoi64Safe(s)
	if !ok {
		return 0
	}
	return int(v)
}

func atoi64Safe(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	var v int64
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		v = v*10 + int64(c-'0')
		if v > 1<<62 {
			return 0, false
		}
	}
	return v, true
}

// parseHexMillis / strconvParseHexNibble 供 requestId 解码。
func parseHexMillis(hex string) (int64, bool) {
	if len(hex) != 12 {
		return 0, false
	}
	var v int64
	for i := 0; i < len(hex); i++ {
		n, err := strconvParseHexNibble(hex[i])
		if err != nil {
			return 0, false
		}
		v = v<<4 | int64(n)
	}
	return v, true
}

func strconvParseHexNibble(c byte) (byte, error) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', nil
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, nil
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, nil
	default:
		return 0, errHexNibble
	}
}

var errHexNibble = &hookHexError{}

type hookHexError struct{}

func (*hookHexError) Error() string { return "invalid hex nibble" }
