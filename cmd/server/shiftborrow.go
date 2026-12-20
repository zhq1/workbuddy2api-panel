// shiftborrow.go 账户池「Shift 凭据只读借用」策略。
//
// 目的：同一账号不要被两个程序各自刷新令牌（RT）。历史掉号复盘显示，Shift 与面板
// 各自登录后持有不同的 RT 代次，任一方用旧 RT 再刷新就会撞 token family revoke，
// 上游把整条 family 撤销 → 两端同时被踢。
//
// 本策略让面板**只借用 Shift 当前访问令牌（AT）**：
//   - 只读扫描 Shift 本地账号库（accounts.json），按 uid 把 AT 注入池内同名账号的
//     Auth.borrowedAT（纯内存），出站请求头自动使用它；
//   - 借用号的 refresh 由 Guard 一律拒绝，零 RT 请求，也不判死/不罚号；
//   - Shift 归属记录显示该 uid 归官方客户端时冻结该号（与其他冻结来源同效果）；
//   - Shift 里找不到该 uid、或该 uid 的 AT 已过期时清除借用态，回退面板自有凭据；
//   - 从不写 Shift 目录、从不把借来的 AT 写进 auths/。
//
// 实时性与磁盘 I/O：每轮只做 3 次 stat（纳秒级、零读盘）；文件 mtime/size 未变就
// 复用上一轮解析结果，Shift 续期/改归属后 5 秒内被发现。即便文件不变，每轮仍按
// 本地表重新判定 AT 是否到期——过期令牌不会因「文件没动」被继续借用。
//
// 关闭（pool.shift_borrow.enabled=false）时本模块完全不启动，行为与引入前一致。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
	"github.com/misakano7545/workbuddy2api-panel/internal/upstream"
)

const (
	// statInterval 是「文件是否变化」的探测周期：只 stat 不读盘，开销可忽略。
	// 真正的全量评估仍按 cfg.ScanIntervalSeconds（缺省 30s）跑一遍，保证过期
	// 令牌即使文件没动也会在周期内被清掉。
	statInterval = 5 * time.Second
	// expirySkew 到期提前量：AT 在 30 秒内到期就当已过期，避免请求飞行途中失效。
	expirySkew = 30 * time.Second
)

// shiftBorrowStats 策略运行快照（面板 /panel/api/shift_borrow 只读展示）。
type shiftBorrowStats struct {
	Enabled       bool      `json:"enabled"`
	AccountsFound int       `json:"accounts_found"`
	Borrowed      int       `json:"borrowed"`
	Frozen        int       `json:"frozen"`
	Fallback      int       `json:"fallback"`
	Expired       int       `json:"expired"`
	FilesRead     int       `json:"files_read"`
	LastScan      time.Time `json:"last_scan"`
	LastError     string    `json:"last_error,omitempty"`
}

// shiftFileSig 是「文件是否变化」的轻量指纹：stat 可得，不需要读文件内容。
type shiftFileSig struct {
	exist   bool
	modTime int64
	size    int64
}

func statShiftFile(path string) shiftFileSig {
	st, err := os.Stat(path)
	if err != nil {
		return shiftFileSig{}
	}
	return shiftFileSig{exist: true, modTime: st.ModTime().UnixNano(), size: st.Size()}
}

type shiftBorrower struct {
	cfg  *Config
	pool *pool.Pool

	mu    sync.RWMutex
	stats shiftBorrowStats

	// cacheMu 保护下面两组解析缓存。只有 stat 指纹变化时才重新 ReadFile+Unmarshal。
	cacheMu sync.Mutex
	accSig  shiftFileSig
	accRows map[string]shiftAccountRow
	accErr  error
	ownSig  shiftFileSig
	lnkSig  shiftFileSig
	owners  map[string]string
}

// shiftAccountRow accounts.json 中本策略真正关心的字段；其余字段一概忽略，
// 尤其 refresh_token 永远不读进内存（防止误用/误写）。
// ExpiresAt 是 Shift 侧的 access token 到期时刻（毫秒 epoch，见 accounts.json）；
// 兼容秒级 epoch 与字符串数字；0/缺失 = 未知（旧数据仍按可借处理，零回归）。
type shiftAccountRow struct {
	UID         string      `json:"uid"`
	AccessToken string      `json:"access_token"`
	ExpiresAt   json.Number `json:"expiresAt"`
}

// expiredAt 把 Shift 的到期时刻换算成本地时间；未知返回零值。
func (r shiftAccountRow) expiredAt() time.Time {
	if r.ExpiresAt == "" {
		return time.Time{}
	}
	n, err := strconv.ParseFloat(string(r.ExpiresAt), 64)
	if err != nil || n <= 0 {
		return time.Time{}
	}
	ms := int64(n)
	if ms < 1_000_000_000_000 { // 秒级 epoch
		ms *= 1000
	}
	return time.UnixMilli(ms)
}

// tokenExpired 判定令牌是否已过期（含提前量）。未知到期时间不拦截。
func (r shiftAccountRow) tokenExpired(now time.Time) bool {
	t := r.expiredAt()
	return !t.IsZero() && !now.Add(expirySkew).Before(t)
}

func newShiftBorrower(cfg *Config, p *pool.Pool) *shiftBorrower {
	return &shiftBorrower{
		cfg:  cfg,
		pool: p,
		stats: shiftBorrowStats{
			Enabled: cfg != nil && cfg.Pool.ShiftBorrow.Enabled,
		},
	}
}

// Start 启动扫描循环。立即跑第一轮；关闭策略时什么都不做（零回归）。
func (b *shiftBorrower) Start(ctx context.Context) {
	if b == nil || b.cfg == nil || !b.cfg.Pool.ShiftBorrow.Enabled {
		return
	}
	interval := time.Duration(b.cfg.Pool.ShiftBorrow.ScanIntervalSeconds) * time.Second
	if interval <= 0 {
		interval = 30 * time.Second
	}
	log.Printf("Shift 凭据只读借用已启用：全量评估 %s / 变更探测 %s（只读，借用号零刷新请求）", interval, statInterval)
	b.scanOnce()
	go func() {
		fast := time.NewTicker(statInterval)
		full := time.NewTicker(interval)
		defer fast.Stop()
		defer full.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-fast.C:
				// 到期判定走内存缓存（零磁盘读）：令牌在两次全量评估之间过期时，
				// 也在 5 秒内停止借用，不必等下一轮全量评估。
				b.expireCached(time.Now())
				// 只 stat：无变化直接跳过，避免每 5 秒读一遍 KB 级 JSON。
				if b.filesChanged() {
					b.scanOnce()
				}
			case <-full.C:
				b.scanOnce()
			}
		}
	}()
}

// filesChanged 仅比较 stat 指纹，零文件内容读取。
func (b *shiftBorrower) filesChanged() bool {
	if b == nil || b.cfg == nil {
		return false
	}
	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()
	if statShiftFile(b.accountsPath()) != b.accSig {
		return true
	}
	if !b.cfg.Pool.ShiftBorrow.FreezeOnOfficialOwner {
		return false
	}
	return statShiftFile(b.ownerPath()) != b.ownSig || statShiftFile(b.linksPath()) != b.lnkSig
}

// Guard 挂在 Client.RefreshGuard 的最前面：借用号一律拒绝刷新。
// 借用态以 Auth 上的借用令牌为准，扫描器更新/清除即时生效。
func (b *shiftBorrower) Guard(uid string, _ string) error {
	if b == nil || b.cfg == nil || !b.cfg.Pool.ShiftBorrow.Enabled || b.pool == nil {
		return nil
	}
	if a := b.pool.AuthByUID(uid); a != nil && a.BorrowedAccessTokenValue() != "" {
		return upstream.ErrRefreshBorrowed
	}
	return nil
}

// IsBorrowed 报告该 uid 当前是否正在借用 Shift AT（面板/诊断用）。
func (b *shiftBorrower) IsBorrowed(uid string) bool {
	if b == nil || b.pool == nil {
		return false
	}
	a := b.pool.AuthByUID(uid)
	return a != nil && a.BorrowedAccessTokenValue() != ""
}

// Stats 返回只读快照（拷贝，避免竞态）。
func (b *shiftBorrower) Stats() map[string]any {
	if b == nil {
		return map[string]any{"enabled": false}
	}
	b.mu.RLock()
	s := b.stats
	b.mu.RUnlock()
	return map[string]any{
		"enabled":        s.Enabled,
		"accounts_found": s.AccountsFound,
		"borrowed":       s.Borrowed,
		"frozen":         s.Frozen,
		"fallback":       s.Fallback,
		"expired":        s.Expired,
		"files_read":     s.FilesRead,
		"last_scan":      s.LastScan,
		"last_error":     s.LastError,
	}
}

func (b *shiftBorrower) shiftDir() string {
	dir := strings.TrimSpace(b.cfg.Pool.ShiftBorrow.ShiftDir)
	if dir != "" {
		return dir
	}
	return resolveShiftDir(b.cfg)
}

func (b *shiftBorrower) accountsPath() string {
	if p := strings.TrimSpace(b.cfg.Pool.ShiftBorrow.AccountsFile); p != "" {
		return p
	}
	return filepath.Join(b.shiftDir(), "accounts.json")
}

func (b *shiftBorrower) ownerPath() string {
	if p := strings.TrimSpace(b.cfg.Pool.ShiftBorrow.OwnerFile); p != "" {
		return p
	}
	return filepath.Join(b.shiftDir(), "credential-owner.json")
}

func (b *shiftBorrower) linksPath() string {
	if p := strings.TrimSpace(b.cfg.Pool.ShiftBorrow.LinksFile); p != "" {
		return p
	}
	return filepath.Join(b.shiftDir(), "session_links.json")
}

// expireCached 用上一轮解析结果判到期：纯内存、零磁盘读，让借用在 5 秒内
// 跟上令牌过期，不等全量评估周期。缓存为空（首轮未跑/读取失败）时不动。
func (b *shiftBorrower) expireCached(now time.Time) {
	if b == nil || b.pool == nil {
		return
	}
	b.cacheMu.Lock()
	rows := make(map[string]shiftAccountRow, len(b.accRows))
	for uid, row := range b.accRows {
		rows[uid] = row
	}
	b.cacheMu.Unlock()
	if len(rows) == 0 {
		return
	}
	for _, st := range b.pool.List() {
		row, ok := rows[st.UID]
		if ok && row.tokenExpired(now) && b.IsBorrowed(st.UID) {
			b.clearBorrow(st.UID)
			b.mu.Lock()
			b.stats.Expired++
			b.mu.Unlock()
			log.Printf("Shift 借用 %s：访问令牌已到期，已回退面板自有凭据", st.UID)
		}
	}
}

// readAccounts 读账号库：stat 指纹未变时复用缓存（零磁盘读）。
func (b *shiftBorrower) readAccounts() (map[string]shiftAccountRow, error, bool) {
	path := b.accountsPath()
	sig := statShiftFile(path)
	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()
	if sig == b.accSig && b.accRows != nil {
		return b.accRows, b.accErr, false
	}
	rows, err := loadShiftAccounts(path)
	b.accRows, b.accErr, b.accSig = rows, err, sig
	return rows, err, true
}

// readOwners 读归属 + 映射：两份文件指纹都没变时复用缓存。
func (b *shiftBorrower) readOwners() (map[string]string, bool) {
	ownerPath, linksPath := b.ownerPath(), b.linksPath()
	osig, lsig := statShiftFile(ownerPath), statShiftFile(linksPath)
	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()
	if osig == b.ownSig && lsig == b.lnkSig && b.owners != nil {
		return b.owners, false
	}
	b.owners = loadShiftOfficialOwners(ownerPath, linksPath)
	b.ownSig, b.lnkSig = osig, lsig
	return b.owners, true
}

// scanOnce 一轮全量评估：对齐借用/冻结/回退/过期。
// 任何文件缺失或格式异常都只记 LastError 并降级为该号回退自有凭据，不 panic、
// 不碰池内其他账号。
func (b *shiftBorrower) scanOnce() {
	accounts, err, readAcc := b.readAccounts()
	owners := map[string]string{}
	readOwn := false
	if err == nil && b.cfg.Pool.ShiftBorrow.FreezeOnOfficialOwner {
		owners, readOwn = b.readOwners()
	}

	now := time.Now()
	s := shiftBorrowStats{
		Enabled:       true,
		AccountsFound: len(accounts),
		LastScan:      now,
		FilesRead:     boolInt(readAcc) + boolInt(readOwn)*2,
	}
	if err != nil {
		s.LastError = err.Error()
	}

	for _, st := range b.pool.List() {
		row, ok := accounts[st.UID]
		if !ok || strings.TrimSpace(row.AccessToken) == "" {
			b.clearBorrow(st.UID)
			s.Fallback++
			continue
		}
		// 令牌已过期：绝不注入。回退面板自有凭据，等 Shift 续期后下一轮跟上。
		if row.tokenExpired(now) {
			b.clearBorrow(st.UID)
			s.Expired++
			continue
		}
		a := b.pool.AuthByUID(st.UID)
		if a == nil {
			continue
		}
		if a.SetBorrowedAccessToken(row.AccessToken) {
			log.Printf("Shift 借用 %s：已跟上新的访问令牌（只读，零刷新）", st.UID)
		}
		// 借用态随 AT 同步透出到 Status，面板账号行实时可见。
		b.pool.SetShiftBorrowed(st.UID, true)
		s.Borrowed++
		freeze := b.cfg.Pool.ShiftBorrow.FreezeOnOfficialOwner && isOfficialOwner(owners[st.UID])
		if b.pool.SetShiftHeld(st.UID, freeze) {
			if freeze {
				log.Printf("Shift 借用 %s：归属官方客户端，已冻结该号全部上游操作", st.UID)
			} else {
				log.Printf("Shift 借用 %s：官方占用解除，已解冻", st.UID)
			}
		}
		if freeze {
			s.Frozen++
		}
	}

	b.mu.Lock()
	b.stats = s
	b.mu.Unlock()
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func (b *shiftBorrower) clearBorrow(uid string) {
	a := b.pool.AuthByUID(uid)
	if a != nil && a.BorrowedAccessTokenValue() != "" {
		a.ClearBorrowedAccessToken()
		log.Printf("Shift 借用 %s：账号库无有效令牌（缺失/过期），已回退面板自有凭据", uid)
	}
	b.pool.SetShiftBorrowed(uid, false)
	b.pool.SetShiftHeld(uid, false)
}

// loadShiftAccounts 只读 accounts.json；兼容顶层数组与 {"accounts":[...]} / {"items":[...]}。
// 重复的 uid 取第一条非空令牌（与 Shift 自己的账号库顺序一致）。
func loadShiftAccounts(path string) (map[string]shiftAccountRow, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]shiftAccountRow{}, nil // 没装 Shift / 未配置：正常回退
		}
		return nil, err
	}
	var rows []shiftAccountRow
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal(raw, &rows); err != nil {
			return nil, err
		}
	} else {
		var doc struct {
			Accounts []shiftAccountRow `json:"accounts"`
			Items    []shiftAccountRow `json:"items"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, err
		}
		rows = append(doc.Accounts, doc.Items...)
	}
	out := make(map[string]shiftAccountRow, len(rows))
	for _, row := range rows {
		uid := strings.TrimSpace(row.UID)
		if uid == "" || strings.TrimSpace(row.AccessToken) == "" {
			continue
		}
		if _, exists := out[uid]; !exists {
			out[uid] = row
		}
	}
	return out, nil
}

// loadShiftOfficialOwners 返回 uid → owner。Shift 的 credential-owner.json 以
// accountId 为键，accountId→uid 映射来自 session_links.json；两份文件都只读。
func loadShiftOfficialOwners(ownerPath, linksPath string) map[string]string {
	out := map[string]string{}
	ownerRaw, err := os.ReadFile(ownerPath)
	if err != nil {
		return out
	}
	var doc struct {
		Accounts map[string]struct {
			Owner string `json:"owner"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal(ownerRaw, &doc); err != nil {
		return out
	}
	aid2uid := map[string]string{}
	if linksRaw, err := os.ReadFile(linksPath); err == nil {
		var links struct {
			Groups []struct {
				Members []struct {
					AccountID string `json:"accountId"`
					UID       string `json:"uid"`
				} `json:"members"`
			} `json:"groups"`
		}
		if err := json.Unmarshal(linksRaw, &links); err == nil {
			for _, g := range links.Groups {
				for _, m := range g.Members {
					if m.AccountID != "" && m.UID != "" {
						aid2uid[m.AccountID] = m.UID
					}
				}
			}
		}
	}
	for aid, entry := range doc.Accounts {
		uid := aid2uid[aid]
		if uid == "" {
			uid = aid // 兼容以 uid 直接作键的部署
		}
		out[uid] = strings.TrimSpace(entry.Owner)
	}
	return out
}

// isOfficialOwner 只有 Shift 明确把凭据交给官方客户端时才冻结；
// shift / web2api / unknown 都不冻结（借用本身不换令牌，不构成多点刷新）。
func isOfficialOwner(owner string) bool {
	switch strings.ToLower(strings.TrimSpace(owner)) {
	case "official_client", "official_client_active":
		return true
	default:
		return false
	}
}

// borrowedUIDs 返回当前借用中的 uid（排序稳定，供自检与面板展示）。
func (b *shiftBorrower) borrowedUIDs() []string {
	if b == nil || b.pool == nil {
		return nil
	}
	out := []string{}
	for _, st := range b.pool.List() {
		if b.IsBorrowed(st.UID) {
			out = append(out, st.UID)
		}
	}
	sort.Strings(out)
	return out
}
