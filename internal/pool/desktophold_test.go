package pool

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
)

// 公共构造：三个号 held/free/other，held 被自动冻结。
func newDesktopHoldPool(t *testing.T) *Pool {
	t.Helper()
	p := New("")
	for _, uid := range []string{"held", "free", "other"} {
		p.Add(&auth.Auth{UID: uid, Nickname: uid, AccessToken: "at-" + uid})
	}
	return p
}

// TC-P1：SetDesktopHeld/DesktopHeld 逐 uid 置位与查询，未知 uid 返回 false。
func TestDesktopHeldSetQuery(t *testing.T) {
	p := newDesktopHoldPool(t)
	defer p.Close()
	if p.DesktopHeld("held") {
		t.Fatal("初始不应冻结")
	}
	if !p.SetDesktopHeld("held", true) {
		t.Fatal("held 应设置成功")
	}
	if !p.DesktopHeld("held") || p.DesktopHeld("free") {
		t.Fatal("仅 held 应冻结")
	}
	if p.SetDesktopHeld("missing", true) {
		t.Fatal("未知 uid 应返回 false")
	}
	p.SetDesktopHeld("held", false)
	if p.DesktopHeld("held") {
		t.Fatal("应可解除")
	}
}

// TC-P2：Status 透出 DesktopHeld，且不影响 OfficialHeld/Disabled/Paused。
func TestDesktopHeldStatusExposed(t *testing.T) {
	p := newDesktopHoldPool(t)
	defer p.Close()
	p.SetDesktopHeld("held", true)
	p.SetOfficialHeld("free", true)
	st1, _ := p.Status("held")
	st2, _ := p.Status("free")
	st3, _ := p.Status("other")
	if !st1.DesktopHeld || st1.OfficialHeld {
		t.Errorf("held 应仅 DesktopHeld: %+v", st1)
	}
	if st2.DesktopHeld || !st2.OfficialHeld {
		t.Errorf("free 应仅 OfficialHeld: %+v", st2)
	}
	if st3.DesktopHeld || st3.OfficialHeld {
		t.Errorf("other 不应冻结: %+v", st3)
	}
}

// TC-P3：healthy/healthyForModel/modelExempt 三个判据都必须排除自动冻结号。
func TestDesktopHeldHealthyExcluded(t *testing.T) {
	p := newDesktopHoldPool(t)
	defer p.Close()
	now := time.Now()
	p.SetDesktopHeld("held", true)
	e, _ := p.byUID["held"], p.byUID["free"]
	if e.healthy(now) {
		t.Fatal("自动冻结号 healthy 应为 false")
	}
	if p.byUID["free"].healthy(now) != true {
		t.Fatal("正常号 healthy 应为 true")
	}
	if e.healthyForModel(now, "any-model") {
		t.Fatal("自动冻结号 healthyForModel 应为 false")
	}
	if e.modelExempt() {
		t.Fatal("自动冻结号不应 modelExempt")
	}
}

// TC-P4：选号兜底 pickEarliestExpiryLocked 排除自动冻结号。
func TestDesktopHeldPickFallbackExcluded(t *testing.T) {
	p := newDesktopHoldPool(t)
	defer p.Close()
	p.SetDesktopHeld("held", true)
	// 正常路径：未冻结号可选，冻结号不可选。
	if got := p.Pick(); got == nil || got.UID == "held" {
		t.Fatalf("正常选号不应选中冻结号: %v", got)
	}
	// 兜底路径：冻结号永不入选（floor/reserve 可能让兜底返回 nil，故只证伪冻结号）。
	for _, uid := range []string{"held", "free", "other"} {
		p.byUID[uid].until = time.Now().Add(time.Hour)
	}
	for i := 0; i < 20; i++ {
		got := p.pickEarliestExpiryLocked(nil, time.Now(), "", "", 0)
		if got != nil && got.UID == "held" {
			t.Fatalf("兜底不应选中冻结号（第 %d 次）", i)
		}
	}
}

// TC-P5：QuotaScanTargets 排除自动冻结号。
func TestDesktopHeldQuotaScanExcluded(t *testing.T) {
	p := newDesktopHoldPool(t)
	defer p.Close()
	p.SetDesktopHeld("held", true)
	targets := p.QuotaScanTargets([]string{"m1"}, 8, time.Now())
	seen := map[string]bool{}
	for _, tg := range targets {
		seen[tg.UID] = true
	}
	if seen["held"] {
		t.Fatal("配额扫描目标不应含自动冻结号")
	}
	if !seen["free"] || !seen["other"] {
		t.Fatalf("正常号应仍参与配额扫描: %v", seen)
	}
}

// TC-P6：SyncDesktopHold 差异驱动——切号 A→B、进程退全解冻、无变化返回空。
func TestDesktopHeldSyncDiffDriven(t *testing.T) {
	p := newDesktopHoldPool(t)
	defer p.Close()
	// 初始：held 在用。
	held, freed := p.SyncDesktopHold(map[string]bool{"held": true})
	if len(held) != 1 || held[0] != "held" || len(freed) != 0 {
		t.Fatalf("首次同步应冻结 held: held=%v freed=%v", held, freed)
	}
	// 无变化：两个空切片。
	held, freed = p.SyncDesktopHold(map[string]bool{"held": true})
	if len(held) != 0 || len(freed) != 0 {
		t.Fatalf("无变化应返回空: held=%v freed=%v", held, freed)
	}
	// 切号 held→free：held 解冻、free 冻结。
	held, freed = p.SyncDesktopHold(map[string]bool{"free": true})
	if len(held) != 1 || held[0] != "free" || len(freed) != 1 || freed[0] != "held" {
		t.Fatalf("切号应 held 解冻/free 冻结: held=%v freed=%v", held, freed)
	}
	// 进程退出：全解冻。
	held, freed = p.SyncDesktopHold(nil)
	if len(held) != 0 || len(freed) != 1 || freed[0] != "free" {
		t.Fatalf("空集合应全解冻: held=%v freed=%v", held, freed)
	}
	if len(p.DesktopHeldUIDs()) != 0 {
		t.Fatal("同步后不应有冻结号")
	}
}

// TC-P7：desktopHeld 与 officialHeld 正交叠加；HeldUIDs 并集去重。
func TestDesktopHeldOrthogonalAndUnion(t *testing.T) {
	p := newDesktopHoldPool(t)
	defer p.Close()
	p.SetOfficialHeld("held", true) // held 手动
	p.SetDesktopHeld("free", true)  // free 自动
	if !p.OfficialHeld("held") || p.DesktopHeld("held") {
		t.Fatal("held 应仅手动")
	}
	if p.OfficialHeld("free") || !p.DesktopHeld("free") {
		t.Fatal("free 应仅自动")
	}
	ids := p.HeldUIDs()
	if len(ids) != 2 || ids[0] != "free" || ids[1] != "held" {
		t.Fatalf("并集应 = [free held]: %v", ids)
	}
}

// TC-P8：desktopHeld 纯内存——不写 state.json，重启加载后不残留冻结。
func TestDesktopHeldNotPersisted(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	p := New(statePath)
	for _, uid := range []string{"held", "free"} {
		p.Add(&auth.Auth{UID: uid, AccessToken: "at-" + uid})
	}
	// 先用一个会标脏的操作触发首次落盘（desktopHeld 本身不标脏）。
	p.SetCredits("held", 100, 0)
	p.Flush()
	p.SetDesktopHeld("held", true)
	p.Flush()
	// state.json 不应含 desktop_held 字段（纯内存）。
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	accounts, _ := doc["accounts"].(map[string]any)
	for uid, v := range accounts {
		m, _ := v.(map[string]any)
		if _, ok := m["desktop_held"]; ok {
			t.Fatalf("%s 的 desktop_held 不应落盘", uid)
		}
	}
	// 重启加载：无残留冻结。
	p.Close()
	p2 := New(statePath)
	defer p2.Close()
	if p2.DesktopHeld("held") {
		t.Fatal("重启后不应残留自动冻结（需重新检测）")
	}
}
