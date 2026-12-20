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
//   - Shift 里找不到该 uid 时清除借用态，自动回退面板自有 auths/ 凭据；
//   - 从不写 Shift 目录、从不把借来的 AT 写进 auths/。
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
	"strings"
	"sync"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
	"github.com/misakano7545/workbuddy2api-panel/internal/upstream"
)

// shiftBorrowStats 策略运行快照（面板 /panel/api/shift_borrow 只读展示）。
type shiftBorrowStats struct {
	Enabled       bool      `json:"enabled"`
	AccountsFound int       `json:"accounts_found"`
	Borrowed      int       `json:"borrowed"`
	Frozen        int       `json:"frozen"`
	Fallback      int       `json:"fallback"`
	LastScan      time.Time `json:"last_scan"`
	LastError     string    `json:"last_error,omitempty"`
}

type shiftBorrower struct {
	cfg  *Config
	pool *pool.Pool

	mu    sync.RWMutex
	stats shiftBorrowStats
}

// shiftAccountRow accounts.json 中本策略真正关心的字段；其余字段一概忽略，
// 尤其 refresh_token 永远不读进内存（防止误用/误写）。
type shiftAccountRow struct {
	UID         string `json:"uid"`
	AccessToken string `json:"access_token"`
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
	log.Printf("Shift 凭据只读借用已启用：扫描 %s（只读，借用号零刷新请求）", b.accountsPath())
	b.scanOnce()
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				b.scanOnce()
			}
		}
	}()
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

// scanOnce 一轮扫描：读三份本地 JSON → 逐账号对齐借用/冻结/回退。
// 任何文件缺失或格式异常都只记 LastError 并降级为该号回退自有凭据，不 panic、
// 不碰池内其他账号。
func (b *shiftBorrower) scanOnce() {
	accounts, err := loadShiftAccounts(b.accountsPath())
	owners := map[string]string{}
	if err == nil && b.cfg.Pool.ShiftBorrow.FreezeOnOfficialOwner {
		owners = loadShiftOfficialOwners(b.ownerPath(), b.linksPath())
	}

	s := shiftBorrowStats{Enabled: true, AccountsFound: len(accounts), LastScan: time.Now()}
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
		a := b.pool.AuthByUID(st.UID)
		if a == nil {
			continue
		}
		if a.SetBorrowedAccessToken(row.AccessToken) {
			log.Printf("Shift 借用 %s：已跟上新的访问令牌（只读，零刷新）", st.UID)
		}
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

func (b *shiftBorrower) clearBorrow(uid string) {
	a := b.pool.AuthByUID(uid)
	if a != nil && a.BorrowedAccessTokenValue() != "" {
		a.ClearBorrowedAccessToken()
		log.Printf("Shift 借用 %s：账号库无对应令牌，已回退面板自有凭据", uid)
	}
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
