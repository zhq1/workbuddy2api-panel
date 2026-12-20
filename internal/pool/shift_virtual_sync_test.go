package pool

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
)

// ---------------------------------------------------------------------------
// Shift 借用槽位 x 重启持久化 回归矩阵
//
// 根因：state.json 不保存 ShiftBorrowVirtual 标记，且启动 SyncToDir 无条件按
// auths 目录剔除账号（借用模式下 auths 为空）。重启后 state 恢复的槽位被删，
// 借用扫描器再按清单重建出空条目，账号挂的模型规则/分组/暂停全部丢失。
// ---------------------------------------------------------------------------

// SV-01：槽位标记 + 规则引用落盘，重启 load 后仍保留且规则判定生效。
func TestShiftVirtualMarkerPersistsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "state.json")

	p1 := New(fp)
	p1.Add(&auth.Auth{UID: "v1", ShiftBorrowVirtual: true})
	r, err := p1.UpsertRule(ModelRule{Name: "白", Mode: RuleModeAllow, Models: []string{"cn:hy4flash"}})
	if err != nil {
		t.Fatalf("UpsertRule: %v", err)
	}
	if _, err := p1.AssignRules("v1", []string{r.ID}); err != nil {
		t.Fatalf("AssignRules: %v", err)
	}
	p1.Flush()

	raw, err := os.ReadFile(fp)
	if err != nil {
		t.Fatalf("读 state.json: %v", err)
	}
	if !strings.Contains(string(raw), `"shift_borrow_virtual": true`) {
		t.Fatalf("state.json 未落盘 shift_borrow_virtual 标记: %s", raw)
	}

	p2 := New(fp)
	if a := p2.AuthByUID("v1"); a == nil || !a.ShiftBorrowVirtual {
		t.Fatalf("重启后 ShiftBorrowVirtual 标记丢失: %+v", a)
	}
	if ids := p2.RuleIDsOf("v1"); len(ids) != 1 || ids[0] != r.ID {
		t.Fatalf("重启后规则引用丢失: %v", ids)
	}
	if p2.RuleBlocked("v1", "hy4flash") {
		t.Error("白名单内的模型应放行")
	}
	if !p2.RuleBlocked("v1", "glm-5.3") {
		t.Error("白名单外的模型应拦住")
	}
}

// SV-02：重启 + 空 auths（SyncToDir(nil)）+ 借用扫描器重建槽位，规则引用仍在。
func TestSyncToDirKeepsVirtualSlotsAfterRestart(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "state.json")

	p1 := New(fp)
	p1.Add(&auth.Auth{UID: "v1", ShiftBorrowVirtual: true})
	p1.Add(&auth.Auth{UID: "v2", ShiftBorrowVirtual: true})
	r, err := p1.UpsertRule(ModelRule{Name: "白", Mode: RuleModeAllow, Models: []string{"cn:hy4flash", "cn:hy4flash-free"}})
	if err != nil {
		t.Fatalf("UpsertRule: %v", err)
	}
	if n, err := p1.ApplyRule(r.ID, []string{"v1", "v2"}, true); err != nil || n != 2 {
		t.Fatalf("ApplyRule: n=%d err=%v", n, err)
	}
	p1.Flush()

	p2 := New(fp)
	p2.SyncToDir(nil) // 启动：auths 目录一个账号文件都没有

	for _, uid := range []string{"v1", "v2"} {
		if _, ok := p2.Status(uid); !ok {
			t.Fatalf("重启 SyncToDir(nil) 后槽位 %s 被误删", uid)
		}
		if ids := p2.RuleIDsOf(uid); len(ids) != 1 || ids[0] != r.ID {
			t.Fatalf("重启 SyncToDir(nil) 后 %s 规则引用丢失: %v", uid, ids)
		}
	}
	if got := len(p2.RuleAssignments()); got != 2 {
		t.Fatalf("RuleAssignments 应保留 2 个账号，got %d", got)
	}

	// 模拟借用扫描器重建槽位（Add 已存在 uid 的虚拟凭证）：引用不能被覆盖。
	p2.Add(&auth.Auth{UID: "v1", ShiftBorrowVirtual: true, Domain: "www.codebuddy.cn"})
	p2.SetShiftBorrowed("v1", true)
	for _, uid := range []string{"v1", "v2"} {
		if ids := p2.RuleIDsOf(uid); len(ids) != 1 || ids[0] != r.ID {
			t.Fatalf("重建后规则引用丢失: %v", ids)
		}
	}
	if p2.RuleBlocked("v1", "hy4flash") {
		t.Error("白名单内的模型应放行")
	}
	if !p2.RuleBlocked("v1", "glm-5.3") {
		t.Error("白名单外的模型应拦住")
	}
}

// SV-03：auths 非空但只有部分真实账号时：真实号按目录删除，借用槽位保留。
func TestSyncToDirKeepsVirtualSlotsWhenRealAccountsPresent(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "state.json")

	p1 := New(fp)
	p1.Add(&auth.Auth{UID: "real1", FilePath: filepath.Join(dir, "workbuddy-1.json")})
	p1.Add(&auth.Auth{UID: "real2", FilePath: filepath.Join(dir, "workbuddy-2.json")})
	p1.Add(&auth.Auth{UID: "v1", ShiftBorrowVirtual: true})
	r, err := p1.UpsertRule(ModelRule{Name: "黑", Mode: RuleModeDeny, Models: []string{"cn:hy4std"}})
	if err != nil {
		t.Fatalf("UpsertRule: %v", err)
	}
	if _, err := p1.ApplyRule(r.ID, []string{"v1"}, true); err != nil {
		t.Fatalf("ApplyRule: %v", err)
	}
	p1.Flush()

	p2 := New(fp)
	p2.SyncToDir([]*auth.Auth{{UID: "real1"}})

	if _, ok := p2.Status("real1"); !ok {
		t.Error("auths 中存在的 real1 应保留")
	}
	if _, ok := p2.Status("real2"); ok {
		t.Error("auths 中不存在的真实账号 real2 应被剔除")
	}
	if _, ok := p2.Status("v1"); !ok {
		t.Error("Shift 借用槽位 v1 不依赖 auths 文件，不应被剔除")
	}
	if ids := p2.RuleIDsOf("v1"); len(ids) != 1 || ids[0] != r.ID {
		t.Fatalf("v1 规则引用丢失: %v", ids)
	}
	if !p2.RuleBlocked("v1", "hy4std") {
		t.Error("v1 应仍被黑名单拦住 hy4std")
	}
}

// SV-04：旧 state.json（无 shift_borrow_virtual 标记）+ 空 auths 重启：
// 空目录护栏保住账号与规则引用，避免一次性清零。
func TestSyncToDirEmptyDirGuardKeepsLegacyState(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "state.json")
	legacy := `{
  "accounts": {"v1": {"credits": 0, "model_rules": ["rid1"]}},
  "model_rules": [{"id": "rid1", "name": "11", "mode": "allow", "models": ["cn:hy4flash"]}]
}`
	if err := os.WriteFile(fp, []byte(legacy), 0o600); err != nil {
		t.Fatalf("写旧 state.json: %v", err)
	}

	p := New(fp)
	p.SyncToDir(nil)

	if _, ok := p.Status("v1"); !ok {
		t.Fatal("空 auths 护栏失效：旧 state 账号被整池清空")
	}
	if ids := p.RuleIDsOf("v1"); len(ids) != 1 || ids[0] != "rid1" {
		t.Fatalf("旧 state 规则引用丢失: %v", ids)
	}
	if p.RuleBlocked("v1", "hy4flash") {
		t.Error("白名单内模型应放行")
	}
	if !p.RuleBlocked("v1", "glm-5.3") {
		t.Error("白名单外模型应拦住")
	}
}

// SV-05：普通模式回归：auths 非空时不在目录里的真实账号仍被剔除。
func TestSyncToDirStillRemovesRealAccountNotInDir(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1"})
	p.Add(&auth.Auth{UID: "u2"})
	p.SyncToDir([]*auth.Auth{{UID: "u2"}})
	if _, ok := p.Status("u1"); ok {
		t.Error("u1 不在 auths 中，应被剔除")
	}
	if _, ok := p.Status("u2"); !ok {
		t.Error("u2 在 auths 中，应保留")
	}
}

// SV-06：占位凭证变为完整凭证导致 realm 变化时，规则展开需按新 realm 重算。
func TestUpsertRealmChangeRecomputesRules(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "v1", ShiftBorrowVirtual: true}) // placeholder：realm 默认 cn
	r, err := p.UpsertRule(ModelRule{Name: "cn-only", Mode: RuleModeAllow, Models: []string{"cn:hy4flash"}})
	if err != nil {
		t.Fatalf("UpsertRule: %v", err)
	}
	if _, err := p.AssignRules("v1", []string{r.ID}); err != nil {
		t.Fatalf("AssignRules: %v", err)
	}
	if !p.RuleBlocked("v1", "glm-5.3") {
		t.Fatal("cn 占位阶段：纯 cn 白名单应封住白名单外模型")
	}

	// 借用扫描器补上真实 Domain：global 号挂纯 cn 白名单 = 这条规则视作没挂。
	p.Add(&auth.Auth{UID: "v1", Domain: "x.workbuddy.ai", ShiftBorrowVirtual: true})
	if p.RuleBlocked("v1", "glm-5.3") {
		t.Error("realm 变为 global 后应重算：跨域白名单不得把号封死")
	}
}

// SV-07：新入池的借用槽位必须置 dirty（否则只 Add 不落盘、重启必丢）；
// 普通账号保持既有「Add 不置 dirty」语义（TestFlushIdempotentWhenClean 守护）。
func TestAddNewAccountMarksDirty(t *testing.T) {
	p := New("")
	p.dirty.Store(false)
	p.Add(&auth.Auth{UID: "n1", ShiftBorrowVirtual: true})
	if !p.dirty.Load() {
		t.Error("新入池的借用槽位未置 dirty，5s flusher 不会落盘")
	}

	p2 := New("")
	p2.dirty.Store(false)
	p2.Add(&auth.Auth{UID: "u1"})
	if p2.dirty.Load() {
		t.Error("普通账号 Add 不应置 dirty（保持既有语义）")
	}
}

// SV-08：昵称/域名/realm 随 state.json 落盘，重启 load 后占位凭证还原展示名与域；
// global 号必须按 global 域展开规则（退化 cn 会把跨域白名单当成没挂，误放行）。
func TestShiftVirtualIdentityPersistsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "state.json")

	p1 := New(fp)
	na := &auth.Auth{UID: "g1", Nickname: "小明", Domain: "x.workbuddy.ai", ShiftBorrowVirtual: true}
	_, _ = na.BackfillRealm()
	p1.Add(na)
	r, err := p1.UpsertRule(ModelRule{Name: "global白", Mode: RuleModeAllow, Models: []string{"global:hy4flash"}})
	if err != nil {
		t.Fatalf("UpsertRule: %v", err)
	}
	if _, err := p1.AssignRules("g1", []string{r.ID}); err != nil {
		t.Fatalf("AssignRules: %v", err)
	}
	p1.Flush()

	raw, err := os.ReadFile(fp)
	if err != nil {
		t.Fatalf("读 state.json: %v", err)
	}
	for _, want := range []string{`"nickname": "小明"`, `"domain": "x.workbuddy.ai"`, `"realm": "global"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("state.json 未落盘 %s: %s", want, raw)
		}
	}

	p2 := New(fp)
	a := p2.AuthByUID("g1")
	if a == nil {
		t.Fatal("重启后槽位丢失")
	}
	if a.Nickname != "小明" {
		t.Errorf("重启后昵称丢失: %q（面板会显示「未命名」）", a.Nickname)
	}
	if a.Domain != "x.workbuddy.ai" || a.Realm() != "global" {
		t.Errorf("重启后域丢失: domain=%q realm=%q", a.Domain, a.Realm())
	}
	if p2.RuleBlocked("g1", "hy4flash") {
		t.Error("global 白名单内的 hy4flash 应放行")
	}
	if !p2.RuleBlocked("g1", "glm-5.3") {
		t.Error("global 白名单外的模型应拦住（realm 退化 cn 时规则会被当作没挂）")
	}
}

// SV-09：旧 state 槽位只有 UID + 虚拟标记（无昵称/域）：RefreshVirtualIdentity 补齐
// 昵称与域、域变化时按新 realm 重算规则展开、置 dirty 落盘；重复调用幂等不写盘。
func TestRefreshVirtualIdentityBackfillsAndRecomputesRules(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "v1", ShiftBorrowVirtual: true}) // 旧 state 恢复：无昵称，realm 默认 cn
	r, err := p.UpsertRule(ModelRule{Name: "cn-only", Mode: RuleModeAllow, Models: []string{"cn:hy4flash"}})
	if err != nil {
		t.Fatalf("UpsertRule: %v", err)
	}
	if _, err := p.AssignRules("v1", []string{r.ID}); err != nil {
		t.Fatalf("AssignRules: %v", err)
	}
	if !p.RuleBlocked("v1", "glm-5.3") {
		t.Fatal("cn 占位阶段：纯 cn 白名单应封住白名单外模型")
	}

	p.dirty.Store(false)
	if !p.RefreshVirtualIdentity("v1", "小李", "x.workbuddy.ai") {
		t.Fatal("补齐昵称与域应返回 true")
	}
	a := p.AuthByUID("v1")
	if a.Nickname != "小李" || a.Domain != "x.workbuddy.ai" {
		t.Fatalf("元数据未补齐: nickname=%q domain=%q", a.Nickname, a.Domain)
	}
	if a.Realm() != "global" {
		t.Fatalf("域变化后 realm 应为 global，实际 %q", a.Realm())
	}
	if !p.dirty.Load() {
		t.Error("补齐后未置 dirty，重启仍会显示未命名")
	}
	if p.RuleBlocked("v1", "glm-5.3") {
		t.Error("realm 变为 global 后应重算：跨域白名单不得把号封死")
	}

	p.dirty.Store(false)
	if p.RefreshVirtualIdentity("v1", "小李", "x.workbuddy.ai") {
		t.Error("相同元数据重复调用应为幂等 false")
	}
	if p.dirty.Load() {
		t.Error("幂等调用不应置 dirty")
	}
}

// SV-10：非借用槽位（真实账号/带 auth 文件账号）与未知 uid 一律拒绝补齐。
func TestRefreshVirtualIdentityRejectsNonVirtual(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "real", Nickname: "真号"})
	if p.RefreshVirtualIdentity("real", "改名", "x.workbuddy.ai") {
		t.Error("真实账号不应被借用元数据补齐")
	}
	if a := p.AuthByUID("real"); a.Nickname != "真号" || a.Domain != "" {
		t.Errorf("真实账号元数据被改写: nickname=%q domain=%q", a.Nickname, a.Domain)
	}
	if p.RefreshVirtualIdentity("missing", "改名", "x.workbuddy.ai") {
		t.Error("未知 uid 应返回 false")
	}
	p.Add(&auth.Auth{UID: "file", FilePath: "/tmp/x.json", Nickname: "文件号", ShiftBorrowVirtual: true})
	if p.RefreshVirtualIdentity("file", "改名", "x.workbuddy.ai") {
		t.Error("带本地 auth 文件的账号不应走槽位补齐")
	}
	if a := p.AuthByUID("file"); a.Nickname != "文件号" {
		t.Errorf("带文件账号昵称被改写: %q", a.Nickname)
	}
}

// SV-11：旧 state.json 完全没有昵称/域/realm 字段：加载不报错，默认空昵称 + cn；
// 补齐后 Flush 落盘，再重启即保留昵称与 global 域（覆盖升级路径）。
func TestLegacyStateWithoutIdentityLoadsAndUpgrades(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "state.json")
	legacy := `{"accounts":{"v1":{"credits":0,"disabled":false,"shift_borrow_virtual":true}}}`
	if err := os.WriteFile(fp, []byte(legacy), 0o600); err != nil {
		t.Fatalf("写旧 state: %v", err)
	}

	p := New(fp)
	a := p.AuthByUID("v1")
	if a == nil || a.Nickname != "" || a.Realm() != "cn" {
		t.Fatalf("旧 state 加载口径异常: %+v", a)
	}
	if !p.RefreshVirtualIdentity("v1", "阿明", "x.workbuddy.ai") {
		t.Fatal("旧 state 槽位补齐应返回 true")
	}
	p.Flush()

	p2 := New(fp)
	a2 := p2.AuthByUID("v1")
	if a2 == nil || a2.Nickname != "阿明" || a2.Domain != "x.workbuddy.ai" || a2.Realm() != "global" {
		t.Fatalf("补齐落盘后重启未保留: %+v", a2)
	}
}

// SV-12：空昵称/空域不得清空既有值；只补昵称时不动域与 realm；Shift 侧换回 cn 域
// 时 realm 跟随回落并重算规则。
func TestRefreshVirtualIdentityEmptyFieldsAndRealmFollow(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "v1", Nickname: "旧名", Domain: "x.workbuddy.ai", ShiftBorrowVirtual: true})
	if p.RefreshVirtualIdentity("v1", "", "") {
		t.Error("空昵称+空域不应产生变更")
	}
	a := p.AuthByUID("v1")
	if a.Nickname != "旧名" || a.Domain != "x.workbuddy.ai" || a.Realm() != "global" {
		t.Fatalf("空值把旧元数据清了: %+v", a)
	}
	if !p.RefreshVirtualIdentity("v1", "新名", "") {
		t.Fatal("仅补昵称应返回 true")
	}
	if a.Nickname != "新名" || a.Domain != "x.workbuddy.ai" || a.Realm() != "global" {
		t.Fatalf("仅补昵称不应动域: nickname=%q domain=%q realm=%q", a.Nickname, a.Domain, a.Realm())
	}

	r, err := p.UpsertRule(ModelRule{Name: "cn-only", Mode: RuleModeAllow, Models: []string{"cn:hy4flash"}})
	if err != nil {
		t.Fatalf("UpsertRule: %v", err)
	}
	if _, err := p.AssignRules("v1", []string{r.ID}); err != nil {
		t.Fatalf("AssignRules: %v", err)
	}
	if p.RuleBlocked("v1", "glm-5.3") {
		t.Fatal("global 阶段纯 cn 白名单视作没挂，不应封号")
	}
	if !p.RefreshVirtualIdentity("v1", "新名", "www.codebuddy.cn") {
		t.Fatal("域改回 cn 应返回 true")
	}
	if a.Realm() != "cn" {
		t.Fatalf("换 cn 域后 realm 应为 cn，实际 %q", a.Realm())
	}
	if !p.RuleBlocked("v1", "glm-5.3") {
		t.Error("realm 回落 cn 后纯 cn 白名单应生效")
	}
}
