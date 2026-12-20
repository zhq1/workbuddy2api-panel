// shiftalign.go 把「Shift 对齐档案自动同步」挂到服务生命周期上。
//
// 只在池配置同时满足 enabled && align_client_identity && align_auto_sync 时启动：
// 启动同步一次，之后每 2 分钟只 stat 本地 Shift 二进制（变了才重同步）、每 6 小时
// 重读源码仓库。同步结果只影响 upstream 的借用对齐档案（UA/TLS 档位），不触碰
// Shift 目录与账号凭据。
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/safefile"
	"github.com/misakano7545/workbuddy2api-panel/internal/upstream"
)

const (
	shiftAlignLocalCheckInterval  = 2 * time.Minute
	shiftAlignRepoRefreshInterval = 6 * time.Hour
	shiftAlignHTTPTimeout         = 8 * time.Second
)

type shiftAlignSyncer struct {
	cfg    *Config
	client *http.Client

	mu            sync.Mutex
	lastLocalKey  string
	lastRepoCheck time.Time
	savedSyncedAt time.Time
}

func newShiftAlignSyncer(cfg *Config) *shiftAlignSyncer {
	return &shiftAlignSyncer{
		cfg:    cfg,
		client: &http.Client{Timeout: shiftAlignHTTPTimeout},
	}
}

func (a *shiftAlignSyncer) profilePath() string {
	if a == nil || a.cfg == nil {
		return "shift_align_profile.json"
	}
	return stateSibling(a.cfg.StateFile, "shift_align_profile.json")
}

// LoadPersisted 读取上次落盘的对齐档案（重启后离线也能沿用上次同步结果）。
func (a *shiftAlignSyncer) LoadPersisted() bool {
	if a == nil || a.cfg == nil {
		return false
	}
	p, ok := upstream.LoadShiftProfileFile(a.profilePath())
	if !ok {
		return false
	}
	stored := upstream.SetShiftProfile(p)
	a.savedSyncedAt = stored.SyncedAt
	log.Printf("Shift 对齐档案已从磁盘恢复：来源=%s 版本=%s UA=%s rustls=%s TLS已验证=%v（同步于 %s）",
		stored.Source, dashIfEmpty(stored.Version), stored.UA, dashIfEmpty(stored.RustlsVersion), stored.TLSVerified, fmtShiftTime(stored.SyncedAt))
	return true
}

// Start 启动自动同步协程；不满足与门时不启动（不改任何行为）。
func (a *shiftAlignSyncer) Start(ctx context.Context, alignEnabled bool) {
	if a == nil || a.cfg == nil || ctx == nil || !shiftAlignActive(a.cfg, alignEnabled) {
		return
	}
	go a.run(ctx)
}

// shiftAlignActive 自动同步启动条件：借用总开关 + 身份对齐 + 自动同步三项与门。
// 任何一项关闭都不启动协程（与关闭借用/关闭对齐时代码完全不参与的行为一致）。
func shiftAlignActive(cfg *Config, alignEnabled bool) bool {
	if cfg == nil || !alignEnabled {
		return false
	}
	sb := cfg.Pool.ShiftBorrow
	return sb.Enabled && sb.AlignClientIdentity && sb.AlignAutoSync
}

func (a *shiftAlignSyncer) run(ctx context.Context) {
	a.SyncNow(ctx, "startup")
	ticker := time.NewTicker(shiftAlignLocalCheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if a.repoDue() || a.localChanged() {
				a.SyncNow(ctx, "periodic")
			}
		}
	}
}

// SyncNow 立即执行一次同步并落盘（串行化，避免启动同步与定时同步并发）。
func (a *shiftAlignSyncer) SyncNow(ctx context.Context, reason string) upstream.ShiftSyncOutcome {
	a.mu.Lock()
	defer a.mu.Unlock()
	sb := a.cfg.Pool.ShiftBorrow
	out := upstream.SyncShiftProfile(ctx, upstream.ShiftSyncOptions{
		AppPath: sb.ShiftAppPath,
		BaseURL: sb.AlignSyncBaseURL,
		Client:  a.client,
	})
	a.lastRepoCheck = time.Now()
	if out.Local.Found {
		a.lastLocalKey = localSnapshotKey(out.Local)
	} else {
		a.lastLocalKey = ""
	}
	newSynced := out.Profile.SyncedAt
	persist := out.NewSynced && (out.Changed || !newSynced.Equal(a.savedSyncedAt))
	if persist {
		if err := a.saveProfile(out.Profile); err != nil {
			log.Printf("WARN: Shift 对齐档案落盘失败（仅内存生效）：%v", err)
		} else {
			a.savedSyncedAt = newSynced
		}
	}
	a.logOutcome(out, reason)
	return out
}

// repoDue 是否到了重读源码仓库的周期。
func (a *shiftAlignSyncer) repoDue() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return time.Since(a.lastRepoCheck) >= shiftAlignRepoRefreshInterval
}

// localChanged 只做路径发现 + stat（不读文件内容），本地 Shift 升级/安装后能触发同步。
func (a *shiftAlignSyncer) localChanged() bool {
	a.mu.Lock()
	prev := a.lastLocalKey
	a.mu.Unlock()
	path := upstream.DiscoverShiftBinary(upstream.ShiftSyncOptions{
		AppPath: a.cfg.Pool.ShiftBorrow.ShiftAppPath,
		Client:  a.client,
	})
	key := ""
	if path != "" {
		if st, err := os.Stat(path); err == nil {
			key = fmt.Sprintf("%s|%d|%d", path, st.Size(), st.ModTime().UnixNano())
		}
	}
	if prev == "" {
		return key != ""
	}
	return key != prev
}

func (a *shiftAlignSyncer) saveProfile(p upstream.ShiftClientProfile) error {
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	path := a.profilePath()
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	return safefile.Write(path, raw, 0o600)
}

func (a *shiftAlignSyncer) logOutcome(out upstream.ShiftSyncOutcome, reason string) {
	// 只在启动、档案变化或发生错误时打印；周期同步无变化保持安静。
	if !out.Changed && reason == "periodic" && out.RepoErr == "" && out.LocalErr == "" {
		return
	}
	p := out.Profile
	log.Printf("Shift 对齐档案同步(%s)：来源=%s 版本=%s 本地版本=%s UA=%s rustls=%s TLS已验证=%v",
		reason, p.Source, dashIfEmpty(p.Version), dashIfEmpty(p.LocalVersion), p.UA, dashIfEmpty(p.RustlsVersion), p.TLSVerified)
	if out.RepoErr != "" {
		log.Printf("WARN: Shift 对齐同步(%s)：源码仓库不可达：%s", reason, out.RepoErr)
	}
	if out.LocalErr != "" {
		log.Printf("WARN: Shift 对齐同步(%s)：本地安装读取失败：%s", reason, out.LocalErr)
	}
	for _, w := range p.Warnings {
		log.Printf("WARN: Shift 对齐同步(%s)：%s", reason, w)
	}
}

func localSnapshotKey(l upstream.ShiftLocalSnapshot) string {
	return fmt.Sprintf("%s|%d|%d", l.Path, l.Size, l.ModTime.UnixNano())
}

func dashIfEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func fmtShiftTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format("2006-01-02 15:04:05")
}

// addShiftAlignStats 把对齐档案摘要并入 /panel/api/shift_borrow 的统计响应。
func addShiftAlignStats(s map[string]any, alignEnabled bool, cfg *Config) {
	if s == nil {
		return
	}
	prof := upstream.CurrentShiftProfile()
	s["align_enabled"] = alignEnabled
	s["align_auto_sync"] = cfg.Pool.ShiftBorrow.AlignAutoSync
	s["align_auto_active"] = alignEnabled && cfg.Pool.ShiftBorrow.AlignAutoSync
	s["align_profile"] = prof
}
