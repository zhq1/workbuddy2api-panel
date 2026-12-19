// addhold.go 新账号入池时的官方客户端占用检测 + 冷静期重检。
//
// 需求：新添加账户时检测该 uid 是否正被本机 WorkBuddy 官方客户端挂着，或最近
// 30 分钟内登录过客户端。挂着 → 立即冻结；仅最近登录 → 先冻结 30 分钟，到期
// 重检：仍被挂着/又登录 → 续期 30 分钟，否则解除。目的：账号刚入池就触发签到 /
// 保活 / 余额，与客户端同一 uid 双续期，是上游判定多点激活强制退出的高发窗口。
//
// 信号源（不读加密 token，只读明文 uid / 时间字段）：
//  1. 认证文件 account.uid + auth.lastRefreshTime（当前登录账号的活跃时刻）；
//  2. 同目录 *.observation.json 的 identity.userId + auth.recovery 事件时间
//     （客户端记录的历史登录恢复事件，能覆盖「当前登的是别的号、但本 uid 刚登过」）；
//  3. 进程门控：进程未运行时只认「最近登录」软信号，不认「正挂着」。
//
// 全部为按事件触发（添加时一次 + 到期重检），无常驻轮询磁盘；进程探测沿用
// desktopProcessRunning（失败 fail-safe：不冻结）。
package main

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
)

// addHoldRecentWindow 最近登录冷静期窗口。超过此窗口未再登录即视为已退出。
const addHoldRecentWindow = 30 * time.Minute

// observationSnapshot 客户端 auth.loss/recovery 观测文件的最小解析结构。
type observationSnapshot struct {
	Identity struct {
		UserID string `json:"userId"`
	} `json:"identity"`
	Facts []struct {
		Name       string `json:"name"`
		Attributes struct {
			OccurredAtMS int64 `json:"occurred_at_ms"`
		} `json:"attributes"`
	} `json:"facts"`
}

// addedAccountDetector 添加账户占用检测器。authFiles/probe/observationDir 均可注入，
// 便于在任意开发机用临时文件做全平台用例（不依赖真机客户端）。
type addedAccountDetector struct {
	pool           *pool.Pool
	authFiles      []string
	probe          desktopProcProbe
	observationDir string // 空 = 从 authFiles[0] 所在目录推断
}

// addHoldDecision 检测结果。Held=true 时调用方应把 uid 冻结到 Until。
type addHoldDecision struct {
	Held   bool
	Reason string
	Until  time.Time
}

// detect 对一个 uid 做占用判定。返回是否冻结、原因、到期时刻。
func (d *addedAccountDetector) detect(uid string) addHoldDecision {
	if uid == "" {
		return addHoldDecision{}
	}
	now := time.Now()

	// 1) 当前认证文件：拿到当前登录 uid 与其最近活跃时刻。
	curUID, lastActive, err := d.currentAuth()
	if err != nil {
		log.Printf("add-hold: 认证文件读取失败 uid=%s: %v（fail-safe，不冻结）", uid, err)
		return addHoldDecision{}
	}

	// 2) 进程门控：进程在线才认「正挂着」；探测失败按未运行处理（fail-safe）。
	running, err := desktopProcessRunning(d.probe)
	if err != nil {
		log.Printf("add-hold: 进程探测失败 uid=%s: %v（fail-safe，不冻结）", uid, err)
		return addHoldDecision{}
	}
	if running && curUID == uid {
		return addHoldDecision{Held: true, Reason: pool.HoldReasonDesktopOnline, Until: now.Add(addHoldRecentWindow)}
	}

	// 3) 最近登录：当前认证 uid 命中且 lastRefreshTime 在窗口内；或观测文件里
	//    该 uid 有窗口内的 auth.recovery 事件。
	if curUID == uid && !lastActive.IsZero() && now.Sub(lastActive) <= addHoldRecentWindow && now.After(lastActive) {
		return addHoldDecision{Held: true, Reason: pool.HoldReasonRecentLogin, Until: lastActive.Add(addHoldRecentWindow)}
	}
	if loginAt, ok := d.recentRecovery(uid, now); ok {
		return addHoldDecision{Held: true, Reason: pool.HoldReasonRecentLogin, Until: loginAt.Add(addHoldRecentWindow)}
	}
	return addHoldDecision{}
}

// currentAuth 读当前登录 uid 与最近活跃时刻（lastRefreshTime，缺则回落文件 mtime）。
// 与 desktop-detect 同一纪律：按目录分组，只认最高优先级且存在文件的组；高优先级
// 文件损坏/过期时不降级读经典目录的历史会话，避免把数月前的旧账号误判为刚登录。
// mtime 未变不读内容由调用频率天然保证（添加时一次 + 到期重检，非周期轮询）。
func (d *addedAccountDetector) currentAuth() (uid string, lastActive time.Time, err error) {
	for _, group := range groupAuthFilesByDir(d.authFiles) {
		groupHasFile := false
		for _, f := range group {
			st, e := os.Stat(f)
			if e != nil {
				if os.IsNotExist(e) {
					continue
				}
				groupHasFile = true
				continue
			}
			groupHasFile = true
			raw, e := os.ReadFile(f)
			if e != nil {
				continue
			}
			var snap clientAuthSnapshot
			if e := json.Unmarshal(raw, &snap); e != nil || snap.Account.UID == "" {
				continue
			}
			if snap.Auth.ExpiresAt > 0 && snap.Auth.ExpiresAt < time.Now().UnixMilli() {
				continue // token 已过期，非在用账号
			}
			active := time.Time{}
			if snap.Auth.LastRefreshTime > 0 {
				active = time.UnixMilli(snap.Auth.LastRefreshTime)
			} else {
				active = st.ModTime()
			}
			return snap.Account.UID, active, nil
		}
		if groupHasFile {
			break // 本组已有文件但不能确定在用账号 → 不降级
		}
		// 目录存在但候选文件全无 = 客户端登出清理；经典目录的历史会话不得补位。
		// 仅当目录本身不存在（旧版客户端）才降级到下一组。
		if st, e := os.Stat(filepath.Dir(group[0])); e == nil && st.IsDir() {
			break
		}
	}
	return "", time.Time{}, nil
}

// recentRecovery 扫描观测文件，返回该 uid 最近一次 auth.recovery 时刻（窗口内）。
func (d *addedAccountDetector) recentRecovery(uid string, now time.Time) (time.Time, bool) {
	dir := d.observationDir
	if dir == "" && len(d.authFiles) > 0 {
		dir = filepath.Dir(d.authFiles[0])
	}
	if dir == "" {
		return time.Time{}, false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return time.Time{}, false
	}
	var latest time.Time
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".observation.json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var snap observationSnapshot
		if err := json.Unmarshal(raw, &snap); err != nil || snap.Identity.UserID != uid {
			continue
		}
		for _, f := range snap.Facts {
			if f.Name != "auth.recovery" || f.Attributes.OccurredAtMS <= 0 {
				continue
			}
			t := time.UnixMilli(f.Attributes.OccurredAtMS)
			if t.After(now) || now.Sub(t) > addHoldRecentWindow {
				continue
			}
			if t.After(latest) {
				latest = t
			}
		}
	}
	return latest, !latest.IsZero()
}

// applyDecision 把检测结果落到 pool。Held 时置位（带到期 + 原因）；未 Held 时不动
// （重检器只对已到期且确实不再占用的号调 Clear，避免误解冻）。
func (d *addedAccountDetector) applyDecision(uid string, dec addHoldDecision) {
	if !dec.Held {
		return
	}
	if d.pool.SetHoldUntil(uid, dec.Until, dec.Reason) {
		log.Printf("add-hold: 冻结 %s（%s，到期 %s；选号+全部上游任务停手）",
			uid, dec.Reason, dec.Until.Format(time.RFC3339))
	}
}

// onAccountAdded 注入到 panel.Config.OnAccountAdded 的回调。返回 (held, reason, until)。
func (d *addedAccountDetector) onAccountAdded(uid string) (bool, string, time.Time) {
	dec := d.detect(uid)
	d.applyDecision(uid, dec)
	return dec.Held, dec.Reason, dec.Until
}

// recheckDue 复查所有到期的冷静期冻结：仍被占用则续期，否则解除。
// 永久人工冻结（holdUntil 零值）不在 HoldDeadlines 里，不受影响。
func (d *addedAccountDetector) recheckDue() {
	due := d.pool.HoldDeadlines()
	if len(due) == 0 {
		return
	}
	now := time.Now()
	uids := make([]string, 0, len(due))
	for uid, until := range due {
		if !now.Before(until) {
			uids = append(uids, uid)
		}
	}
	sort.Strings(uids)
	for _, uid := range uids {
		dec := d.detect(uid)
		if dec.Held {
			if d.pool.SetHoldUntil(uid, dec.Until, dec.Reason) {
				log.Printf("add-hold: 续期 %s（%s，新到期 %s）", uid, dec.Reason, dec.Until.Format(time.RFC3339))
			}
			continue
		}
		if d.pool.SetOfficialHeld(uid, false) {
			log.Printf("add-hold: 解除 %s（冷静期到期，未再检测到官方客户端占用）", uid)
		}
	}
}

// startAddHoldRecheck 启动冷静期重检 goroutine。interval 建议 30s（仅遍历内存中的
// 到期表，无磁盘 I/O；到期才触发 detect 读一次认证文件）。
func startAddHoldRecheck(ctx context.Context, d *addedAccountDetector, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				d.recheckDue()
			}
		}
	}()
}

// newAddedAccountDetector 从配置构造检测器（生产路径）。
func newAddedAccountDetector(cfg *Config, p *pool.Pool) *addedAccountDetector {
	return &addedAccountDetector{
		pool:      p,
		authFiles: desktopDetectAuthFiles(cfg),
		probe:     desktopDetectProcProbe(cfg),
	}
}
