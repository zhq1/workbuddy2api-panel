// shiftdisplay.go Shift 账户信息只读展示供给。
//
// 借用 Shift AT 的号在网关内没有可刷新凭据，自己的状态/余额/模型限流快照
// 经常是空的或过期的；Shift 自己维护的 JSON 更权威。本模块只读这四个文件：
//
//	session_links.json          accountId → uid
//	accounts.json               昵称/域/变体/过期/最近使用
//	credit_usage_snapshots.json 余额
//	rate_limit_state.json       模型限额与恢复时刻
//
// 纯内存缓存 + mtime/size 指纹，文件未变零读盘。不写 Shift 目录、不发上游请求、
// 不写回 pool 状态——只给 /panel/api/overview 展示层覆盖字段。
package main

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/panel"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
)

const shiftDisplayMaxRows = 8

type shiftDisplayReader struct {
	dir      string
	links    string
	accounts string
	snaps    string
	rates    string
	maxAge   time.Duration

	mu      sync.Mutex
	sig     string
	byUID   map[string]*panel.ShiftAccountDisplay
	lastErr string
}

func newShiftDisplayReader(cfg *Config) *shiftDisplayReader {
	if cfg == nil || !cfg.Pool.ShiftBorrow.Enabled || !cfg.Pool.ShiftBorrow.CreditSnapshotEnabled {
		return nil
	}
	dir := strings.TrimSpace(cfg.Pool.ShiftBorrow.ShiftDir)
	if dir == "" {
		dir = resolveShiftDir(cfg)
	}
	if dir == "" {
		return nil
	}
	links := strings.TrimSpace(cfg.Pool.ShiftBorrow.LinksFile)
	if links == "" {
		links = filepath.Join(dir, "session_links.json")
	}
	snaps := strings.TrimSpace(cfg.Pool.ShiftBorrow.CreditSnapshotFile)
	if snaps == "" {
		snaps = filepath.Join(dir, "credit_usage_snapshots.json")
	}
	age := time.Duration(cfg.Pool.ShiftBorrow.CreditSnapshotMaxAgeMinutes) * time.Minute
	if age <= 0 {
		age = 30 * time.Minute
	}
	return &shiftDisplayReader{
		dir:      dir,
		links:    links,
		accounts: filepath.Join(dir, "accounts.json"),
		snaps:    snaps,
		rates:    filepath.Join(dir, "rate_limit_state.json"),
		maxAge:   age,
		byUID:    map[string]*panel.ShiftAccountDisplay{},
	}
}

// Info 返回 uid 的 Shift 展示补充（副本）。nil = 无可用数据，调用方保留网关自身值。
func (r *shiftDisplayReader) Info(uid string) *panel.ShiftAccountDisplay {
	if r == nil || strings.TrimSpace(uid) == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.reloadIfChanged() {
		return nil
	}
	d := r.byUID[uid]
	if d == nil {
		return nil
	}
	cp := *d
	cp.RateLimited = append([]pool.RateLimitedModel(nil), d.RateLimited...)
	return &cp
}

func (r *shiftDisplayReader) logErr(err error) {
	msg := err.Error()
	if msg != r.lastErr {
		log.Printf("WARN: Shift 展示快照读取失败（只读跳过）: %v", err)
		r.lastErr = msg
	}
}

func statSig(path string) (string, os.FileInfo, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", nil, err
	}
	return strconv.FormatInt(fi.ModTime().UnixNano(), 10) + ":" + strconv.FormatInt(fi.Size(), 10), fi, nil
}

// reloadIfChanged 只在四个源文件 mtime/size 变化时重读。返回是否有可用展示表。
func (r *shiftDisplayReader) reloadIfChanged() bool {
	paths := []string{r.links, r.accounts, r.snaps, r.rates}
	sigs := make([]string, 0, len(paths))
	for _, p := range paths {
		s, _, err := statSig(p)
		if err != nil {
			if r.lastErr != "missing:"+p {
				log.Printf("WARN: Shift 展示快照不可用（只读跳过）: %s: %v", p, err)
				r.lastErr = "missing:" + p
			}
			return false
		}
		sigs = append(sigs, s)
	}
	sig := strings.Join(sigs, "|")
	if sig == r.sig {
		return len(r.byUID) > 0
	}

	rawLinks, err := os.ReadFile(r.links)
	if err != nil {
		r.logErr(err)
		return false
	}
	var links struct {
		Groups []struct {
			Members []struct {
				AccountID string `json:"accountId"`
				UID       string `json:"uid"`
			} `json:"members"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(rawLinks, &links); err != nil {
		r.logErr(err)
		return false
	}
	acct2uid := map[string]string{}
	for _, g := range links.Groups {
		for _, m := range g.Members {
			if m.AccountID != "" && m.UID != "" {
				acct2uid[m.AccountID] = m.UID
			}
		}
	}

	// accounts.json 自带 uid 字段，直接用它；accountId 仅用于补齐 links 缺失的旧数据。
	rawAccounts, err := os.ReadFile(r.accounts)
	if err != nil {
		r.logErr(err)
		return false
	}
	var accs []struct {
		ID             string `json:"id"`
		UID            string `json:"uid"`
		Nickname       string `json:"nickname"`
		Domain         string `json:"domain"`
		Variant        string `json:"variant"`
		ExpiresAt      int64  `json:"expiresAt"`
		LastUsedAt     int64  `json:"lastUsedAt"`
		LastUsedClient string `json:"lastUsedClient"`
	}
	if err := json.Unmarshal(rawAccounts, &accs); err != nil {
		r.logErr(err)
		return false
	}
	byUID := map[string]*panel.ShiftAccountDisplay{}
	for _, a := range accs {
		uid := a.UID
		if uid == "" {
			uid = acct2uid[a.ID]
		}
		if uid == "" {
			continue
		}
		byUID[uid] = &panel.ShiftAccountDisplay{
			Nickname:       a.Nickname,
			Domain:         a.Domain,
			Variant:        a.Variant,
			ExpiresAt:      a.ExpiresAt,
			LastUsedAt:     a.LastUsedAt,
			LastUsedClient: a.LastUsedClient,
			Source:         "来自 WorkBuddy",
		}
		if a.ID != "" {
			acct2uid[a.ID] = uid
		}
	}

	// 积分快照：按 accountId→uid 取最新一条，超出 maxAge 的不展示。
	rawSnaps, err := os.ReadFile(r.snaps)
	if err != nil {
		r.logErr(err)
		return false
	}
	var snaps []shiftCreditRow
	if err := json.Unmarshal(rawSnaps, &snaps); err != nil {
		r.logErr(err)
		return false
	}
	creditStamp := map[string]int64{}
	for _, row := range snaps {
		uid := acct2uid[row.AccountID]
		if uid == "" {
			uid = row.AccountID
		}
		d := byUID[uid]
		if d == nil || row.TS <= creditStamp[uid] {
			continue
		}
		if row.TS > 0 && time.Since(time.UnixMilli(row.TS)) > r.maxAge {
			continue
		}
		d.CreditsRemain = nonNegInt64(row.Remaining)
		d.CreditsTotal = nonNegInt64(row.Total)
		creditStamp[uid] = row.TS
	}

	// 模型限额：只展示未到期的 resetAt，按恢复时刻升序，最多 8 行。
	rawRates, err := os.ReadFile(r.rates)
	if err != nil {
		r.logErr(err)
		return false
	}
	var rateState struct {
		Events []struct {
			AccountID string `json:"accountId"`
			Model     string `json:"model"`
			ResetAt   int64  `json:"resetAt"`
			Source    string `json:"source"`
			HitCount  int    `json:"hitCount"`
		} `json:"events"`
	}
	if err := json.Unmarshal(rawRates, &rateState); err != nil {
		r.logErr(err)
		return false
	}
	now := time.Now().UnixMilli()
	byUIDRates := map[string][]pool.RateLimitedModel{}
	for _, e := range rateState.Events {
		if e.ResetAt <= now || e.Model == "" {
			continue
		}
		uid := acct2uid[e.AccountID]
		if uid == "" {
			continue
		}
		// Shift 的 source 是内部标识（workbuddy-cn 等），截图口径统一显示「来自 WorkBuddy」。
		source := "WorkBuddy"
		if e.Source != "" && e.Source != "workbuddy-cn" {
			source = e.Source
		}
		reset := time.UnixMilli(e.ResetAt)
		byUIDRates[uid] = append(byUIDRates[uid], pool.RateLimitedModel{
			Model:   e.Model,
			Kind:    "rate_limit",
			Until:   reset,
			ResetAt: reset,
			Reason:  "来自 " + source,
		})
	}
	for uid, rows := range byUIDRates {
		sort.Slice(rows, func(i, j int) bool {
			if rows[i].ResetAt.Equal(rows[j].ResetAt) {
				return rows[i].Model < rows[j].Model
			}
			return rows[i].ResetAt.Before(rows[j].ResetAt)
		})
		if len(rows) > shiftDisplayMaxRows {
			rows = rows[:shiftDisplayMaxRows]
		}
		if d := byUID[uid]; d != nil {
			d.RateLimited = rows
		}
	}

	r.byUID = byUID
	r.sig = sig
	r.lastErr = ""
	return len(r.byUID) > 0
}
