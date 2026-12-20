package panel

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TC-U4d：账号行自动冻结态——「官方客户端使用中 · 自动冻结」标签 + held 高亮 +
// 禁用态「自动冻结中」按钮（不可人工解除），且不显示标记/暂停/恢复按钮。
func TestAppJSAccountRowDesktopHeldControls(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const assert = require('assert');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function renderAccounts('), end = src.indexOf('async function loadOverview(');
assert.ok(start >= 0 && end > start, 'renderAccounts not found');
const tb = { innerHTML: '' };
const ctx = {
  String, Number, Math, Date, Object, Array, JSON, RegExp, console,
  document: { activeElement: null },
  accountProxyHTML: () => '',
  $: id => (id === 'accBody' ? tb : null),
  setHTML: (el, html) => { el.innerHTML = html; },
  esc: s => String(s == null ? '' : s), dur: () => '1m', ago: () => '刚刚',
  remarkName: (uid, html) => html,
  accRealmFilter: 'all', lastAccountsList: [],
  accGroupFilter: '', lastVisibleAccounts: [], syncGroupFilter: () => {},
  syncStateFilter: () => {}, ACC_STATES: [], accStateFilter: '',
  accSel: new Set(), syncAccSelBar: () => {},
  rateLimitRowsHtml: () => '', formatTokenCount: () => '0', formatLatency: () => '-', formatRate: () => '-',
  inFlightCell: s => '<td>' + (s.in_flight || 0) + '</td>', pkExpiryText: () => '0m',
  disabledKind: () => ({ label:'已禁用', tone:'warn', action:'' }), disabledAge: () => '3 天前',
  officialHoldEnabled: true, desktopDetectEnabled: true,
};
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.renderAccounts = renderAccounts;', ctx);
const base = { uid:'u1', nickname:'A', credits:100, credits_total:100, success_count:1, err_total:0 };

// 自动冻结行。
ctx.renderAccounts([Object.assign({}, base, { desktop_held: true })]);
assert.ok(tb.innerHTML.includes('官方客户端使用中'), '自动冻结行应有自动冻结标签: ' + tb.innerHTML);
assert.ok(/class="off held"/.test(tb.innerHTML), '自动冻结行应高亮: ' + tb.innerHTML);
assert.ok(tb.innerHTML.includes('自动冻结中'), '自动冻结行应显示自动冻结中按钮');
assert.ok(!tb.innerHTML.includes('data-a="hold"'), '自动冻结行不应显示标记按钮');
assert.ok(!tb.innerHTML.includes('data-a="unhold"'), '自动冻结行不应显示人工解除按钮');
assert.ok(!tb.innerHTML.includes('data-a="pause"'), '自动冻结行不应显示暂停选号');
assert.ok(!tb.innerHTML.includes('data-a="resume"'), '自动冻结行不应显示恢复选号');

// 手动冻结行仍显示可解除（与自动区分）。
ctx.renderAccounts([Object.assign({}, base, { official_held: true })]);
assert.ok(tb.innerHTML.includes('手动标记'), '手动冻结行应标注手动来源: ' + tb.innerHTML);
assert.ok(tb.innerHTML.includes('data-a="unhold"'), '手动冻结行应可解除');

// 正常行不受影响。
ctx.renderAccounts([Object.assign({}, base)]);
assert.ok(tb.innerHTML.includes('data-a="hold"'), '正常行应显示标记按钮');
assert.ok(!tb.innerHTML.includes('自动冻结中'), '正常行不应显示自动冻结中');
console.log('desktop held row controls passed');`
	path := filepath.Join(t.TempDir(), "deskhold-row.cjs")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path, "app.js").CombinedOutput(); err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
}

// TC-U3d：顶部徽标区分自动/手动计数——自动2手动1显示「占用 3（自动 2 / 手动 1）」。
func TestAppJSOfficialHoldBadgeCounts(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const assert = require('assert');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function renderOfficialHoldBadge('), end = src.indexOf('async function loadOverview(');
assert.ok(start >= 0 && end > start, 'badge fn not found');
const badge = { className: '', textContent: '', title: '' };
const ctx = {
  String, Number, console,
  $: id => (id === 'accOfficialHoldState' ? badge : null),
  officialHoldEnabled: true, desktopDetectEnabled: true,
};
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.renderOfficialHoldBadge = renderOfficialHoldBadge;', ctx);

ctx.renderOfficialHoldBadge({ official_held: 1, desktop_held: 2, held_total: 3 });
assert.ok(badge.textContent.includes('3 个占用'), '应显示总数: ' + badge.textContent);
assert.ok(badge.textContent.includes('自动 2'), '应显示自动数: ' + badge.textContent);
assert.ok(badge.textContent.includes('手动 1'), '应显示手动数: ' + badge.textContent);
assert.ok(badge.className.includes('warn'), '有占用应为 warn');

// 无占用：仍显示已启用 0 占用。
ctx.renderOfficialHoldBadge({ official_held: 0, desktop_held: 0, held_total: 0 });
assert.ok(badge.textContent.includes('0 个占用'), '无占用应显示 0: ' + badge.textContent);

// 自动检测关闭、手动开启：徽标仍可见。
ctx.desktopDetectEnabled = false;
ctx.renderOfficialHoldBadge({ official_held: 0, desktop_held: 0, held_total: 0 });
assert.ok(badge.className.includes('warn'), '手动开启时徽标仍 warn');
console.log('official hold badge counts passed');`
	path := filepath.Join(t.TempDir(), "deskhold-badge.cjs")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path, "app.js").CombinedOutput(); err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
}
