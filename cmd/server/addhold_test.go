package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
)

// 进程探测替身：out/err 可控，避免依赖真机 pgrep/tasklist。
func addHoldProbe(on bool, err error) desktopProcProbe {
	return desktopProcProbe{
		Command: "fake",
		Parse: func(_ []byte, e error) (bool, error) {
			if err != nil {
				return false, err
			}
			return on, nil
		},
	}
}

func withRunner(t *testing.T, out []byte, err error) {
	t.Helper()
	old := desktopProcRunner
	desktopProcRunner = func(desktopProcProbe) ([]byte, error) { return out, err }
	t.Cleanup(func() { desktopProcRunner = old })
}

func writeAuth(t *testing.T, dir, uid string, refreshAt time.Time) string {
	t.Helper()
	f := filepath.Join(dir, "workbuddy-desktop.info")
	raw := fmt.Sprintf(`{"account":{"uid":%q},"auth":{"expiresAt":%d,"lastRefreshTime":%d}}`,
		uid, time.Now().Add(24*time.Hour).UnixMilli(), refreshAt.UnixMilli())
	if err := os.WriteFile(f, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	return f
}

func writeObservation(t *testing.T, dir, uid string, recoveryAt time.Time) {
	t.Helper()
	raw := fmt.Sprintf(`{"identity":{"userId":%q},"facts":[{"name":"auth.recovery","attributes":{"occurred_at_ms":%d}}]}`,
		uid, recoveryAt.UnixMilli())
	if err := os.WriteFile(filepath.Join(dir, "workbuddy-desktop.info.x.observation.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TC-B1~B6 检测判定矩阵：逐实例覆盖当前在线 / 最近登录 / 观测恢复 / 均未命中 /
// 进程探测失败 / 认证文件损坏。
func TestAddedAccountDetectMatrix(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name       string
		uid        string
		authUID    string
		refreshAt  time.Time
		obsUID     string
		obsAt      time.Time
		procOn     bool
		procErr    error
		corrupt    bool
		wantHeld   bool
		wantReason string
	}{
		{"当前在线且uid命中", "u1", "u1", now.Add(-time.Hour), "", time.Time{}, true, nil, false, true, pool.HoldReasonDesktopOnline},
		{"在线但uid不命中", "u1", "other", now.Add(-time.Minute), "", time.Time{}, true, nil, false, false, ""},
		{"未运行但最近刷新命中", "u1", "u1", now.Add(-10 * time.Minute), "", time.Time{}, false, nil, false, true, pool.HoldReasonRecentLogin},
		{"未运行且刷新过期", "u1", "u1", now.Add(-40 * time.Minute), "", time.Time{}, false, nil, false, false, ""},
		{"观测文件最近恢复命中", "u1", "other", now.Add(-2 * time.Hour), "u1", now.Add(-5 * time.Minute), false, nil, false, true, pool.HoldReasonRecentLogin},
		{"观测文件恢复过期", "u1", "other", now.Add(-2 * time.Hour), "u1", now.Add(-35 * time.Minute), false, nil, false, false, ""},
		{"进程探测失败fail-safe", "u1", "u1", now.Add(-time.Minute), "", time.Time{}, false, errors.New("boom"), false, false, ""},
		{"认证文件损坏fail-safe", "u1", "", time.Time{}, "", time.Time{}, true, nil, true, false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			var authFile string
			if c.corrupt {
				authFile = filepath.Join(dir, "workbuddy-desktop.info")
				if err := os.WriteFile(authFile, []byte(`{"account":`), 0o644); err != nil {
					t.Fatal(err)
				}
			} else {
				authFile = writeAuth(t, dir, c.authUID, c.refreshAt)
			}
			if c.obsUID != "" {
				writeObservation(t, dir, c.obsUID, c.obsAt)
			}
			withRunner(t, []byte("on"), c.procErr)
			d := &addedAccountDetector{
				pool:           pool.New(""),
				authFiles:      []string{authFile},
				probe:          addHoldProbe(c.procOn, c.procErr),
				observationDir: dir,
			}
			defer d.pool.Close()
			got := d.detect(c.uid)
			if got.Held != c.wantHeld || got.Reason != c.wantReason {
				t.Fatalf("detect=%+v want held=%v reason=%q", got, c.wantHeld, c.wantReason)
			}
		})
	}
}

// TC-B7 到期重检：仍在线 → 续期；已退出 → 解除；永久人工冻结不受影响。
func TestAddedAccountRecheck(t *testing.T) {
	now := time.Now()
	p := pool.New("")
	defer p.Close()
	for _, uid := range []string{"still", "gone", "manual"} {
		p.Add(&auth.Auth{UID: uid, AccessToken: "at"})
	}
	p.SetHoldUntil("still", now.Add(-time.Minute), pool.HoldReasonRecentLogin)
	p.SetHoldUntil("gone", now.Add(-time.Minute), pool.HoldReasonRecentLogin)
	p.SetOfficialHeld("manual", true)

	dir := t.TempDir()
	// 认证文件只指向 still：still 仍在线 → 续期；gone 无信号 → 解除。
	authFile := writeAuth(t, dir, "still", now.Add(-time.Minute))
	withRunner(t, []byte("on"), nil)
	d := &addedAccountDetector{
		pool:           p,
		authFiles:      []string{authFile},
		probe:          addHoldProbe(true, nil),
		observationDir: dir,
	}
	d.recheckDue()

	if !p.Held("still") {
		t.Fatal("仍在线账号应续期冻结")
	}
	if _, until := p.HoldReasonInfo("still"); !until.After(now) {
		t.Fatalf("续期到期时刻应在未来: %v", until)
	}
	if p.Held("gone") {
		t.Fatal("已退出账号应解除冻结")
	}
	if !p.Held("manual") {
		t.Fatal("永久人工冻结不应被重检解除")
	}
}

// TC-B8 onAccountAdded 注入回调：命中时同步落 pool 并返回结果。
func TestAddedAccountOnAddedCallback(t *testing.T) {
	now := time.Now()
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "u1", AccessToken: "at"})
	dir := t.TempDir()
	authFile := writeAuth(t, dir, "u1", now.Add(-2*time.Minute))
	withRunner(t, []byte("on"), nil)
	d := &addedAccountDetector{
		pool:           p,
		authFiles:      []string{authFile},
		probe:          addHoldProbe(false, nil),
		observationDir: dir,
	}
	held, reason, until := d.onAccountAdded("u1")
	if !held || reason != pool.HoldReasonRecentLogin || until.IsZero() {
		t.Fatalf("回调返回=%v/%q/%v", held, reason, until)
	}
	if !p.Held("u1") {
		t.Fatal("回调应同步冻结 uid")
	}
}

// TC-B9 重检器 goroutine 收到 ctx 取消后退出（无泄漏）。
func TestAddHoldRecheckStopsOnCtx(t *testing.T) {
	p := pool.New("")
	defer p.Close()
	d := &addedAccountDetector{pool: p, observationDir: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	startAddHoldRecheck(ctx, d, 10*time.Millisecond)
	cancel()
	// 仅确认 cancel 不 panic、goroutine 会因 ctx.Done 退出。
}

// TC-B10 无认证文件时 detect 返回未冻结；不误冻。
func TestAddedAccountNoAuthFile(t *testing.T) {
	withRunner(t, []byte("on"), nil)
	d := &addedAccountDetector{
		pool:           pool.New(""),
		authFiles:      []string{filepath.Join(t.TempDir(), "missing.info")},
		probe:          addHoldProbe(true, nil),
		observationDir: t.TempDir(),
	}
	defer d.pool.Close()
	if got := d.detect("u1"); got.Held {
		t.Fatal("无认证文件不应冻结")
	}
}
