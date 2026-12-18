package pool

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
)

// TC-B-pool1 SetHoldUntil 置位/到期表/原因透出，逐实例验证。
func TestHoldUntilState(t *testing.T) {
	p := New("")
	defer p.Close()
	for _, uid := range []string{"u1", "u2"} {
		p.Add(&auth.Auth{UID: uid, AccessToken: "at"})
	}
	until := time.Now().Add(30 * time.Minute)
	if !p.SetHoldUntil("u1", until, HoldReasonRecentLogin) {
		t.Fatal("SetHoldUntil 失败")
	}
	if !p.Held("u1") || !p.OfficialHeld("u1") {
		t.Fatal("带到期冻结应同时置 officialHeld")
	}
	if r, got := p.HoldReasonInfo("u1"); r != HoldReasonRecentLogin || !got.Equal(until) {
		t.Fatalf("reason/until=%q/%v", r, got)
	}
	deadlines := p.HoldDeadlines()
	if len(deadlines) != 1 || !deadlines["u1"].Equal(until) {
		t.Fatalf("到期表=%v", deadlines)
	}
	if st, _ := p.Status("u1"); st.HoldReason != HoldReasonRecentLogin || !st.HoldUntil.Equal(until) {
		t.Fatalf("Status 未透出 hold 字段: %+v", st)
	}
	// 幂等：同参数再调不产生额外效果
	if !p.SetHoldUntil("u1", until, HoldReasonRecentLogin) {
		t.Fatal("幂等调用应成功")
	}
	// 解除：清 reason/until
	if !p.SetOfficialHeld("u1", false) {
		t.Fatal("解除失败")
	}
	if p.Held("u1") || len(p.HoldDeadlines()) != 0 {
		t.Fatal("解除后不应残留冻结或到期项")
	}
	if r, got := p.HoldReasonInfo("u1"); r != "" || !got.IsZero() {
		t.Fatalf("解除后 reason/until 应清空: %q/%v", r, got)
	}
}

// TC-B-pool2 人工标记（无到期）不进到期表，重检器不会误解冻。
func TestManualHoldNotInDeadlines(t *testing.T) {
	p := New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "m", AccessToken: "at"})
	p.SetOfficialHeld("m", true)
	if r, _ := p.HoldReasonInfo("m"); r != HoldReasonManual {
		t.Fatalf("人工标记 reason=%q want manual", r)
	}
	if len(p.HoldDeadlines()) != 0 {
		t.Fatal("人工冻结无到期，不应进到期表")
	}
}

// TC-B-pool3 持久化：冷静期到期时刻与原因跨重启保留（避免重启窗口被当成未冻结）。
func TestHoldUntilPersist(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	until := time.Now().Add(23 * time.Minute).UTC().Truncate(time.Second)

	p := New(statePath)
	p.Add(&auth.Auth{UID: "p", AccessToken: "at"})
	p.SetHoldUntil("p", until, HoldReasonDesktopOnline)
	p.Flush() // 强制落盘（正常由 5s 防抖）
	p.Close()

	p2 := New(statePath)
	defer p2.Close()
	if !p2.Held("p") {
		t.Fatal("重启后冷静期冻结应保留")
	}
	if r, got := p2.HoldReasonInfo("p"); r != HoldReasonDesktopOnline || !got.Equal(until) {
		t.Fatalf("重启后 reason/until=%q/%v want %q/%v", r, got, HoldReasonDesktopOnline, until)
	}
	raw, _ := os.ReadFile(statePath)
	var doc struct {
		Accounts map[string]json.RawMessage `json:"accounts"`
	}
	_ = json.Unmarshal(raw, &doc)
	if len(doc.Accounts) == 0 {
		t.Fatalf("state.json 无 accounts: %s", raw)
	}
}
