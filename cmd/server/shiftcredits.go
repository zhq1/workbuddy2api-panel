// shiftcredits.go Shift 积分快照只读供给。
//
// 借用 Shift AT 的号（含官方持有被冻结的号）不再向 billing 查余额：
// 那些请求常被上游 401 拒绝，且冻结号发任何上游请求都会撞 token family revoke。
// Shift 自己续期时把积分快照写进 credit_usage_snapshots.json，本模块只读这个文件，
// 按 session_links.json 的 accountId→uid 映射取该 uid 最新一条快照，纯内存缓存 +
// mtime/size 指纹，文件未变零读盘。从不写 Shift 目录。
package main

import (
	"encoding/json"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// shiftCreditRow 是 credit_usage_snapshots.json 的单条记录。
// remaining/total 是浮点积分（如 181.76000033），写进 pool 时取非负整数。
type shiftCreditRow struct {
	AccountID string  `json:"accountId"`
	Remaining float64 `json:"remaining"`
	Total     float64 `json:"total"`
	TS        int64   `json:"ts"` // 毫秒时间戳
	Variant   string  `json:"variant"`
}

type shiftCreditReader struct {
	dir     string
	links   string
	snaps   string
	maxAge  time.Duration
	mu      sync.Mutex
	sig     string
	byUID   map[string]shiftCreditRow
	lastErr string
}

func newShiftCreditReader(cfg *Config) *shiftCreditReader {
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
	age := time.Duration(cfg.Pool.ShiftBorrow.CreditSnapshotMaxAgeMinutes) * time.Minute
	if age <= 0 {
		age = 30 * time.Minute
	}
	links := strings.TrimSpace(cfg.Pool.ShiftBorrow.LinksFile)
	if links == "" {
		links = filepath.Join(dir, "session_links.json")
	}
	snaps := strings.TrimSpace(cfg.Pool.ShiftBorrow.CreditSnapshotFile)
	if snaps == "" {
		snaps = filepath.Join(dir, "credit_usage_snapshots.json")
	}
	return &shiftCreditReader{
		dir:    dir,
		links:  links,
		snaps:  snaps,
		maxAge: age,
		byUID:  map[string]shiftCreditRow{},
	}
}

func (r *shiftCreditReader) snapshotsPath() string { return r.snaps }

// Credit 返回 uid 的最新积分快照。(0,0,false) 表示无可用快照，调用方回落上游。
func (r *shiftCreditReader) Credit(uid string) (remain, total int64, ok bool) {
	if r == nil || strings.TrimSpace(uid) == "" {
		return 0, 0, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.reloadIfChanged() {
		return 0, 0, false
	}
	row, found := r.byUID[uid]
	if !found {
		return 0, 0, false
	}
	// 快照时间必须落在maxAge内；未来时间戳（时钟偏差）按 0 处理，不判过期。
	age := time.Since(time.UnixMilli(row.TS))
	if age > r.maxAge {
		return 0, 0, false
	}
	remain = nonNegInt64(row.Remaining)
	total = nonNegInt64(row.Total)
	return remain, total, true
}

func nonNegInt64(v float64) int64 {
	if v <= 0 || v != v || v > 1e15 {
		return 0
	}
	// math.Round 而非 FormatFloat('f',0)：后者是银行家舍入（0.5→0），
	// 积分口径用常规四舍五入（0.5→1）。
	n := int64(math.Round(v))
	if n < 0 {
		return 0
	}
	return n
}

// reloadIfChanged 只在两个源文件 mtime/size 变化时重读。返回是否有可用快照表。
func (r *shiftCreditReader) reloadIfChanged() bool {
	sp, lp := r.snapshotsPath(), r.links
	ss, se := os.Stat(sp)
	ls, le := os.Stat(lp)
	if se != nil || le != nil {
		if r.lastErr == "" {
			log.Printf("WARN: Shift 积分快照不可用（只读跳过）: snapshots=%v links=%v", se, le)
			r.lastErr = "missing"
		}
		return false
	}
	sig := strconv.FormatInt(ss.ModTime().UnixNano(), 10) + ":" + strconv.FormatInt(ss.Size(), 10) +
		"|" + strconv.FormatInt(ls.ModTime().UnixNano(), 10) + ":" + strconv.FormatInt(ls.Size(), 10)
	if sig == r.sig {
		return len(r.byUID) > 0
	}
	raw, err := os.ReadFile(sp)
	if err != nil {
		r.logErr(err)
		return false
	}
	var rows []shiftCreditRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		r.logErr(err)
		return false
	}
	linkRaw, err := os.ReadFile(lp)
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
	if err := json.Unmarshal(linkRaw, &links); err != nil {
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
	byUID := map[string]shiftCreditRow{}
	for _, row := range rows {
		uid := acct2uid[row.AccountID]
		if uid == "" {
			uid = row.AccountID // 兼容直接用 uid 当 accountId 的旧快照
		}
		prev, exists := byUID[uid]
		if !exists || row.TS > prev.TS {
			byUID[uid] = row
		}
	}
	r.byUID = byUID
	r.sig = sig
	r.lastErr = ""
	return len(r.byUID) > 0
}

func (r *shiftCreditReader) logErr(err error) {
	msg := err.Error()
	if msg != r.lastErr {
		log.Printf("WARN: Shift 积分快照读取失败（只读跳过）: %v", err)
		r.lastErr = msg
	}
}
