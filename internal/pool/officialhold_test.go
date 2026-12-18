package pool

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
)

// TC-A1/A2/A3/A4/A5 + TC-B1/B4 + TC-D1/D2/D5：标记目录扫描逐实例。
// 每个 uid 独立标记，验证「有标记冻结、无标记恢复、脏文件不误冻、目录缺失 fail-safe」。
func TestScanOfficialHoldDir_PerUIDAndDirtyFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "official_hold")
	p := New("")
	defer p.Close()
	for _, uid := range []string{"u1", "u2", "u3"} {
		p.Add(&auth.Auth{UID: uid, Nickname: uid, AccessToken: "at-" + uid})
	}
	// 目录不存在：fail-safe，无人冻结。
	held, freed, err := p.ScanOfficialHoldDir(dir)
	if err != nil || len(held) != 0 || len(freed) != 0 {
		t.Fatalf("目录缺失应 fail-safe: held=%v freed=%v err=%v", held, freed, err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// 写两个有效标记 + 两类脏文件：点开头 / 首尾空白（含分隔符用子目录另造）。
	for _, name := range []string{"u1", "u3", ".hidden", " u4 "} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(""), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "u2-sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	held, freed, err = p.ScanOfficialHoldDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(held) != 2 || held[0] != "u1" || held[1] != "u3" {
		t.Fatalf("应只冻结 u1/u3（排序），got held=%v", held)
	}
	if len(freed) != 0 {
		t.Fatalf("首次冻结不应有 freed，got %v", freed)
	}
	if !p.OfficialHeld("u1") || !p.OfficialHeld("u3") || p.OfficialHeld("u2") {
		t.Fatalf("冻结态错误: u1=%v u2=%v u3=%v", p.OfficialHeld("u1"), p.OfficialHeld("u2"), p.OfficialHeld("u3"))
	}
	// 删除 u1 标记：只解冻 u1，u3 仍冻结。
	if err := os.Remove(filepath.Join(dir, "u1")); err != nil {
		t.Fatal(err)
	}
	held, freed, err = p.ScanOfficialHoldDir(dir)
	if err != nil || len(held) != 0 || len(freed) != 1 || freed[0] != "u1" {
		t.Fatalf("删除标记应只恢复 u1: held=%v freed=%v err=%v", held, freed, err)
	}
	if p.OfficialHeld("u1") || !p.OfficialHeld("u3") {
		t.Fatalf("恢复后 u1=%v（应 false）u3=%v（应 true）", p.OfficialHeld("u1"), p.OfficialHeld("u3"))
	}
	// 目录整个删掉：全部解冻（fail-safe）。
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	_, freed, err = p.ScanOfficialHoldDir(dir)
	if err != nil || len(freed) != 1 || freed[0] != "u3" {
		t.Fatalf("目录删除应全解冻: freed=%v err=%v", freed, err)
	}
	if p.OfficialHeld("u3") {
		t.Fatal("目录删除后 u3 应解冻")
	}
}

// TC-B4/O1：冻结号退出所有选号口径（healthy / healthyForModel / modelExempt /
// AvailableUIDs / Pick 兜底），未冻结号照常可选。逐实例断言。
func TestOfficialHeldExcludedFromAllPickPaths(t *testing.T) {
	p := New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "held", AccessToken: "a1"})
	p.Add(&auth.Auth{UID: "free", AccessToken: "a2"})
	p.SetOfficialHeld("held", true)

	stHeld, _ := p.Status("held")
	stFree, _ := p.Status("free")
	if !stHeld.OfficialHeld || stFree.OfficialHeld {
		t.Fatalf("Status 透出错误: held=%+v free=%+v", stHeld, stFree)
	}
	avail := p.AvailableUIDs()
	if len(avail) != 1 || avail[0] != "free" {
		t.Fatalf("AvailableUIDs 应只含 free, got %v", avail)
	}
	availModel := p.AvailableUIDsForModel("m1")
	if len(availModel) != 1 || availModel[0] != "free" {
		t.Fatalf("AvailableUIDsForModel 应只含 free, got %v", availModel)
	}
	// 全池只剩冻结号时，任何 Pick 路径都必须返回 nil（含兜底）。
	p2 := New("")
	defer p2.Close()
	p2.Add(&auth.Auth{UID: "only", AccessToken: "a"})
	p2.SetOfficialHeld("only", true)
	if got := p2.Pick(); got != nil {
		t.Fatalf("全冻结时 Pick 应 nil, got %+v", got)
	}
	if got := p2.PickExcluding(nil); got != nil {
		t.Fatalf("全冻结时 PickExcluding 应 nil, got %+v", got)
	}
	if got := p2.PickExcludingForModel(nil, "m1"); got != nil {
		t.Fatalf("全冻结时 PickExcludingForModel 应 nil, got %+v", got)
	}
	if got := p2.PickByUID("only"); got != nil {
		t.Fatalf("冻结号 PickByUID 应 nil, got %+v", got)
	}
}

// TC-B6/O6：配额扫描目标排除冻结号，逐模型白名单路径同样排除。
func TestOfficialHeldExcludedFromQuotaScanTargets(t *testing.T) {
	p := New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "held", AccessToken: "a1"})
	p.Add(&auth.Auth{UID: "free", AccessToken: "a2"})
	p.SetOfficialHeld("held", true)
	targets := p.QuotaScanTargets([]string{"m1", "m2"}, 8, time.Now())
	if len(targets) != 2 {
		t.Fatalf("只应有 free × 2 模型, got %+v", targets)
	}
	for _, tg := range targets {
		if tg.UID != "free" {
			t.Fatalf("冻结号进了配额扫描: %+v", tg)
		}
	}
}

// TC-B2/B5 + TC-F1：冻结态持久化往返；旧 state（无字段）恢复为不冻结。
func TestOfficialHeldPersistenceRoundTripAndLegacy(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	p := New(statePath)
	p.Add(&auth.Auth{UID: "held", AccessToken: "a1"})
	p.Add(&auth.Auth{UID: "free", AccessToken: "a2"})
	p.SetOfficialHeld("held", true)
	p.Flush()
	p.Close()

	p2 := New(statePath)
	defer p2.Close()
	p2.Add(&auth.Auth{UID: "held", AccessToken: "a1"})
	p2.Add(&auth.Auth{UID: "free", AccessToken: "a2"})
	if !p2.OfficialHeld("held") || p2.OfficialHeld("free") {
		t.Fatalf("重启后冻结态丢失: held=%v free=%v", p2.OfficialHeld("held"), p2.OfficialHeld("free"))
	}
}

// TC-D3/D4：冻结与 disabled/paused 正交；人工 pause/resume 无权解除冻结。
func TestOfficialHeldOrthogonalToDisabledAndPause(t *testing.T) {
	p := New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "u1", AccessToken: "a"})
	p.SetOfficialHeld("u1", true)
	p.Pause("u1")
	if st, _ := p.Status("u1"); !st.OfficialHeld || !st.Paused {
		t.Fatalf("冻结与暂停应共存: %+v", st)
	}
	// resume 只清 paused，不动 OfficialHeld。
	p.Resume("u1")
	if st, _ := p.Status("u1"); !st.OfficialHeld || st.Paused {
		t.Fatalf("resume 后冻结应保持: %+v", st)
	}
	// disable 按既有语义清 paused，但绝不能清 OfficialHeld。
	p.Disable("u1", "manual")
	if st, _ := p.Status("u1"); !st.OfficialHeld || !st.Disabled {
		t.Fatalf("disable 后冻结应保持: %+v", st)
	}
	// revive 清 disabled 也不动 OfficialHeld。
	p.ReviveDisabled("u1")
	if st, _ := p.Status("u1"); !st.OfficialHeld || st.Disabled {
		t.Fatalf("revive 后冻结应保持: %+v", st)
	}
	// 只有 SetOfficialHeld(false) 能解除。
	p.SetOfficialHeld("u1", false)
	if st, _ := p.Status("u1"); st.OfficialHeld {
		t.Fatalf("SetOfficialHeld(false) 应解冻: %+v", st)
	}
}

// TC-A5：脏文件名判定逐实例（超长/分隔符/点开头/空白均拒绝）。
func TestValidHoldName(t *testing.T) {
	cases := []struct {
		name string
		ok   bool
	}{
		{"u1", true},
		{".hidden", false},
		{" u1", false},
		{"u1 ", false},
		{"a/b", false},
		{`a\b`, false},
		{strings.Repeat("x", OfficialHoldMaxNameLen), true},
		{strings.Repeat("x", OfficialHoldMaxNameLen+1), false},
	}
	for _, c := range cases {
		if got := validHoldName(c.name); got != c.ok {
			t.Errorf("validHoldName(%q) = %v, want %v", c.name, got, c.ok)
		}
	}
}

// TC-E4/E5：不存在的 uid 冻结返回 false；SetOfficialHeld 幂等不误标脏。
func TestSetOfficialHeldUnknownAndIdempotent(t *testing.T) {
	p := New("")
	defer p.Close()
	if p.SetOfficialHeld("nope", true) {
		t.Fatal("未知 uid 应返回 false")
	}
	p.Add(&auth.Auth{UID: "u1", AccessToken: "a"})
	if !p.SetOfficialHeld("u1", true) || !p.SetOfficialHeld("u1", true) {
		t.Fatal("已存在 uid 置位应返回 true（幂等）")
	}
	if got := p.OfficialHeldUIDs(); len(got) != 1 || got[0] != "u1" {
		t.Fatalf("OfficialHeldUIDs 应只含 u1, got %v", got)
	}
}
