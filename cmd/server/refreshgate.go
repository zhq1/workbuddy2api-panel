// refreshgate.go 刷新前 owner 闸门（Web2API 侧 fail-closed）。
//
// 背景（issue #88 + 本地三组铁证）：官方客户端 / Shift / Web2API 各自持有同一
// 账号的 refresh token。任一方拿上一代 RT 续签，服务端判定 token family 重放，
// 撤销整条 family —— 三方一起失效，客户端 profile logout 还会撤销全部 MCP 凭证。
//
// 既有 desktopHeld 只挡「此刻客户端在用」，解冻后上一代 RT 仍会撞车。本闸门
// 在**每次 refresh 前**追加两道判定（只读内存快照，无磁盘写）：
//  1. owner：Shift credential-owner.json 中该 uid 仍属 official_client（经
//     session_links.json 的 accountId→uid 映射）→ 拒绝，RT 请求为 0；
//  2. 代次：客户端 auth 的 lastRefreshTime 晚于本方 RT 的 iat，或 Shift 记录的
//     rtJtiPrefix 与本方 RT 的 jti 前缀不一致 → 拒绝，RT 请求为 0。
//
// 只用 stat 的 mtime/size 做变更指纹；指纹未变且未到复核间隔时直接用内存快照。
package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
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

const ownerGateDefaultInterval = 20 * time.Second

type refreshOwnerInfo struct {
	owner         string
	rtJtiPrefix   string
	lastRefreshAt time.Time // 客户端 auth 的 lastRefreshTime（毫秒）
}

type ownerGate struct {
	enabled   bool
	p         *pool.Pool
	shiftDir  string
	authFiles []string
	interval  time.Duration

	mu        sync.Mutex
	fp        string
	lastCheck time.Time
	owners    map[string]refreshOwnerInfo
	logSeen   map[string]string
	loads     int // 成功加载快照次数；仅用于验证 mtime 缓存未重复读盘
}

func resolveShiftDir(cfg *Config) string {
	if cfg == nil {
		return ""
	}
	dir := strings.TrimSpace(cfg.Pool.RefreshOwnerGate.ShiftDir)
	if dir != "" {
		return dir
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".workbuddy-shift")
	}
	return ""
}

func newOwnerGate(cfg *Config, p *pool.Pool) *ownerGate {
	if cfg == nil || p == nil {
		return nil
	}
	shiftDir := resolveShiftDir(cfg)
	return &ownerGate{
		enabled:   cfg.Pool.RefreshOwnerGate.Enabled,
		p:         p,
		shiftDir:  shiftDir,
		authFiles: desktopDetectAuthFiles(cfg),
		interval:  ownerGateDefaultInterval,
		logSeen:   map[string]string{},
	}
}

// Check 实现 upstream.Client.RefreshGuard。任何拒绝都必须零 RT 请求。
func (g *ownerGate) Check(uid string, refreshToken string) error {
	if g == nil || !g.enabled {
		return nil
	}
	// 冻结判定未就绪 / 已被占用：与 AllowDispatch 同口径，且更早生效。
	if !g.p.HoldReady() || g.p.Held(uid) {
		return upstream.ErrRefreshOwnerBlocked
	}
	// 上游已明确 revoke 的 family：在 owner/代次判定之前直接停刷，零 RT 请求。
	if g.p.RevokeBlocked(uid) {
		return upstream.ErrRefreshRevoked
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	fp, statErr := g.fingerprint()
	needReload := g.owners == nil || g.lastCheck.IsZero() ||
		time.Since(g.lastCheck) >= g.interval || fp != g.fp
	if needReload {
		owners, err := g.load()
		if err != nil {
			// 从未成功读到过权威态 → fail-closed：宁可不续期，也不能拿旧 RT 撞 family。
			if g.owners == nil {
				return fmt.Errorf("%w: owner state unreadable: %v", upstream.ErrRefreshBlocked, err)
			}
			g.logOnce("owner-gate", "snapshot", "snapshot stale (read error): "+err.Error())
		} else {
			g.owners = owners
			g.fp = fp
			g.lastCheck = time.Now()
			g.loads++
		}
	}
	if statErr != nil && g.owners == nil {
		return fmt.Errorf("%w: owner files unreadable: %v", upstream.ErrRefreshBlocked, statErr)
	}

	info, known := g.owners[uid]
	if !known {
		return nil // 独占号：Shift 与客户端都没认领，正常续期
	}
	// owner 非空且不是 web2api 自己：客户端/Shift 仍是这枚 RT 的主人。
	owner := strings.ToLower(strings.TrimSpace(info.owner))
	if owner != "" && owner != "web2api" {
		g.logOnce(uid, "owner", "owner="+owner+" → refresh blocked")
		return upstream.ErrRefreshOwnerBlocked
	}
	// owner 已显式接回 web2api：本方是唯一续期主机，不再拿客户端 auth 的
	// lastRefreshTime 否定自己（否则重登接回后仍会被旧客户端记录挡死）。
	if owner == "web2api" {
		return nil
	}
	// 代次比对：任一侧晚于本方 iat / jti 前缀不同 → 本方 RT 已是上一代。
	if prefix := upstream.RefreshTokenJTIPrefix(refreshToken); prefix != "" && info.rtJtiPrefix != "" &&
		!strings.EqualFold(prefix, info.rtJtiPrefix) {
		g.logOnce(uid, "jti", "RT generation mismatch → refresh blocked")
		return upstream.ErrRefreshGenerationMismatch
	}
	if !info.lastRefreshAt.IsZero() {
		iat := refreshTokenIssuedAt(refreshToken)
		if !iat.IsZero() && info.lastRefreshAt.After(iat.Add(ownerGateClockSkew)) {
			g.logOnce(uid, "iat", "client refreshed after our RT was issued → refresh blocked")
			return upstream.ErrRefreshGenerationMismatch
		}
	}
	return nil
}

const ownerGateClockSkew = 5 * time.Second

// logOnce 同一 (uid, 原因) 只打一次，避免每轮保活刷屏。
func (g *ownerGate) logOnce(uid, kind, msg string) {
	key := uid + "|" + kind
	if g.logSeen[key] == msg {
		return
	}
	g.logSeen[key] = msg
	log.Printf("owner-gate: %s %s", key, msg)
}

// fingerprint 只 stat 不读内容。文件缺失是正常态（无 Shift / 客户端未登录），
// 不计入错误；权限错等其它错误单独返回，由 Check 决定 fail-closed。
func (g *ownerGate) fingerprint() (string, error) {
	paths := []string{
		filepath.Join(g.shiftDir, "credential-owner.json"),
		filepath.Join(g.shiftDir, "session_links.json"),
	}
	paths = append(paths, g.authFiles...)
	var parts []string
	var firstErr error
	for _, p := range paths {
		st, err := os.Stat(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		parts = append(parts, fmt.Sprintf("%s|%d|%d", p, st.ModTime().UnixNano(), st.Size()))
	}
	return strings.Join(parts, ";"), firstErr
}

type shiftOwnerDoc struct {
	Accounts map[string]struct {
		Owner       string `json:"owner"`
		RtJtiPrefix string `json:"rtJtiPrefix"`
		UpdatedAt   int64  `json:"updatedAt"`
	} `json:"accounts"`
}

type shiftLinksDoc struct {
	Groups []struct {
		Members []struct {
			AccountID string `json:"accountId"`
			UID       string `json:"uid"`
		} `json:"members"`
	} `json:"groups"`
}

// load 只读构建 owner 快照。硬错误（JSON 损坏/权限错）返回给 Check 决定
// fail-closed；文件不存在是正常态，等价于「无人认领」。
func (g *ownerGate) load() (map[string]refreshOwnerInfo, error) {
	out := make(map[string]refreshOwnerInfo)
	var ownerDoc shiftOwnerDoc
	var linksDoc shiftLinksDoc
	if _, err := readOptionalJSON(filepath.Join(g.shiftDir, "credential-owner.json"), &ownerDoc); err != nil {
		return nil, err
	}
	if _, err := readOptionalJSON(filepath.Join(g.shiftDir, "session_links.json"), &linksDoc); err != nil {
		return nil, err
	}
	accountToUID := make(map[string]string, len(linksDoc.Groups)*2)
	for _, grp := range linksDoc.Groups {
		for _, m := range grp.Members {
			if m.AccountID != "" && m.UID != "" {
				accountToUID[m.AccountID] = m.UID
			}
		}
	}
	for accountID, entry := range ownerDoc.Accounts {
		uid := accountToUID[accountID]
		if uid == "" {
			continue // 认领记录没有 uid 映射，无法作用到池内账号
		}
		info := out[uid]
		info.owner = entry.Owner
		info.rtJtiPrefix = entry.RtJtiPrefix
		out[uid] = info
	}
	if err := g.loadClientAuth(out); err != nil {
		return nil, err
	}
	return out, nil
}

// loadClientAuth 与桌面检测同纪律：按认证目录分组，最高优先级组有文件就只在
// 该组判定；该组文件损坏返回错误（fail-safe 不降级读经典目录的历史会话）。
func (g *ownerGate) loadClientAuth(out map[string]refreshOwnerInfo) error {
	type candidate struct {
		path  string
		mtime time.Time
	}
	for _, group := range groupAuthFilesByDir(g.authFiles) {
		var cands []candidate
		for _, f := range group {
			st, err := os.Stat(f)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return err
			}
			cands = append(cands, candidate{f, st.ModTime()})
		}
		if len(cands) == 0 {
			continue // 整个目录无候选文件 → 旧版客户端，允许降级
		}
		sort.Slice(cands, func(i, j int) bool { return cands[i].mtime.After(cands[j].mtime) })
		raw, err := os.ReadFile(cands[0].path)
		if err != nil {
			return err
		}
		var snap clientAuthSnapshot
		if err := json.Unmarshal(raw, &snap); err != nil {
			return err
		}
		if uid := snap.Account.UID; uid != "" {
			info := out[uid]
			if snap.Auth.LastRefreshTime > 0 {
				info.lastRefreshAt = time.UnixMilli(snap.Auth.LastRefreshTime)
			}
			out[uid] = info
		}
		return nil
	}
	return nil
}

func readOptionalJSON(path string, dst any) (bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	return true, nil
}

// refreshTokenIssuedAt 取 RT 的 JWT iat（秒）。缺失/非法返回零值。
func refreshTokenIssuedAt(rt string) time.Time {
	parts := strings.Split(rt, ".")
	if len(parts) != 3 {
		return time.Time{}
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}
	}
	var payload struct {
		IAT int64 `json:"iat"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil || payload.IAT <= 0 {
		return time.Time{}
	}
	return time.Unix(payload.IAT, 0)
}
