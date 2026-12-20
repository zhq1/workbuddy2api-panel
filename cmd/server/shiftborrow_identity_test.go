package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
)

// 覆盖矩阵 SB-VIRT-08：重启后旧槽位（state 恢复，无昵称/域）由扫描器按 Shift 账号库补齐昵称与域；
// Shift 侧改名 / nickname 缺失回落 profile_raw.nickname / 换域后 realm 跟随；真实账号不受影响。
func TestShiftBorrowBackfillsVirtualIdentity(t *testing.T) {
	b, p, realAuth, dir := newBorrowTestRig(t)
	// 旧 state 恢复的槽位：只有 UID + 虚拟标记，没有昵称/域（realm 默认 cn）
	p.Add(&auth.Auth{UID: "v1", ShiftBorrowVirtual: true})
	manifest := filepath.Join(dir, "shift_borrow_accounts.json")
	if err := os.WriteFile(manifest, []byte(`{"version":1,"uids":["v1"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	accounts := filepath.Join(dir, "accounts.json")
	first := `[{"uid":"v1","nickname":"阿明","domain":"x.workbuddy.ai","access_token":"shift-at-1"}]`
	if err := os.WriteFile(accounts, []byte(first), 0o600); err != nil {
		t.Fatal(err)
	}

	b.scanOnce()

	a := p.AuthByUID("v1")
	if a == nil {
		t.Fatal("槽位 v1 丢失")
	}
	if a.Nickname != "阿明" {
		t.Errorf("槽位昵称未补齐（面板会显示未命名）: %q", a.Nickname)
	}
	if a.Domain != "x.workbuddy.ai" || a.Realm() != "global" {
		t.Errorf("槽位域未补齐: domain=%q realm=%q", a.Domain, a.Realm())
	}
	if realAuth.Nickname != "" || realAuth.Domain != "" {
		t.Errorf("真实账号被借用元数据污染: %+v", realAuth)
	}

	// Shift 侧改名 + 换回 cn 域：nickname 为空时回落 profile_raw.nickname。
	second := `[{"uid":"v1","nickname":"","profile_raw":{"nickname":"备用名"},"domain":"www.codebuddy.cn","access_token":"shift-at-2"}]`
	if err := os.WriteFile(accounts, []byte(second), 0o600); err != nil {
		t.Fatal(err)
	}
	b.scanOnce()

	a = p.AuthByUID("v1")
	if a.Nickname != "备用名" {
		t.Errorf("改名未同步/未回落 profile_raw.nickname: %q", a.Nickname)
	}
	if a.Domain != "www.codebuddy.cn" || a.Realm() != "cn" {
		t.Errorf("换域后未跟随: domain=%q realm=%q", a.Domain, a.Realm())
	}
	// Shift 目录只读：扫描与补齐不得改写 accounts.json。
	after, err := os.ReadFile(accounts)
	if err != nil || string(after) != second {
		t.Fatalf("Shift accounts.json 被改写: %q err=%v", after, err)
	}
}
