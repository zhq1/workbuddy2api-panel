package panel

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TC-U4/U5：功能开启态——占用行高亮 + 「解除」按钮；未占用行「标记占用」按钮。
// 逐状态验证，禁止只测一种状态代表全部。
func TestAppJSAccountRowOfficialHoldControls(t *testing.T) {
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
  officialHoldEnabled: true,
};
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.renderAccounts = renderAccounts;', ctx);
const base = { uid:'u1', nickname:'A', credits:100, credits_total:100, success_count:1, err_total:0 };

ctx.renderAccounts([Object.assign({}, base, { official_held: true })]);
assert.ok(tb.innerHTML.includes('官方客户端占用'), '占用行应有占用标签: ' + tb.innerHTML);
assert.ok(/class="off held"/.test(tb.innerHTML), '占用行应加 held 高亮类: ' + tb.innerHTML);
assert.ok(tb.innerHTML.includes('data-a="unhold"'), '开启态应显示解除按钮');
assert.ok(!tb.innerHTML.includes('data-a="hold"'), '占用行不应重复显示标记按钮');
assert.ok(!tb.innerHTML.includes('data-a="pause"'), '占用行不应显示暂停选号');
assert.ok(!tb.innerHTML.includes('data-a="resume"'), '占用行不应显示恢复选号');

ctx.renderAccounts([Object.assign({}, base)]);
assert.ok(tb.innerHTML.includes('data-a="hold"'), '未占用行应显示标记占用按钮');
assert.ok(!tb.innerHTML.includes('data-a="unhold"'), '未占用行不应显示解除按钮');
assert.ok(tb.innerHTML.includes('data-a="pause"'), '未占用行仍保留暂停选号');
assert.ok(!/class="off held"/.test(tb.innerHTML), '未占用行不应高亮');

// 功能关闭态：不显示任何标记/解除按钮，占用号仍提示「占用中」。
ctx.officialHoldEnabled = false;
ctx.renderAccounts([Object.assign({}, base, { official_held: true })]);
assert.ok(tb.innerHTML.includes('占用中'), '关闭态占用号应显示占用中');
assert.ok(!tb.innerHTML.includes('data-a="unhold"'), '关闭态不应有解除按钮');
ctx.renderAccounts([Object.assign({}, base)]);
assert.ok(!tb.innerHTML.includes('data-a="hold"'), '关闭态不应有标记按钮');
console.log('official hold controls passed');`
	path := filepath.Join(t.TempDir(), "offhold-controls.cjs")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path, "app.js").CombinedOutput(); err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
}

// TC-U3：账户池顶部徽标逐状态——启用(0 占用)/启用(N 占用)/关闭，文案与颜色均不同。
func TestAppJSOfficialHoldBadgeStates(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const assert = require('assert');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function renderOfficialHoldBadge('), end = src.indexOf('async function loadOverview(');
assert.ok(start >= 0 && end > start, 'renderOfficialHoldBadge not found');
const badge = { className: '', textContent: '', title: '' };
const ctx = {
  Number, console,
  $: id => (id === 'accOfficialHoldState' ? badge : null),
  officialHoldEnabled: true,
};
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.renderOfficialHoldBadge = renderOfficialHoldBadge;', ctx);

ctx.renderOfficialHoldBadge({ official_held: 0 });
assert.ok(badge.className.includes('warn'), '启用态徽标应为 warn');
assert.ok(badge.textContent.includes('已启用') && badge.textContent.includes('0 个占用'), '启用 0 占用文案: ' + badge.textContent);

ctx.renderOfficialHoldBadge({ official_held: 3 });
assert.ok(badge.textContent.includes('3 个占用'), '启用 N 占用文案: ' + badge.textContent);

ctx.officialHoldEnabled = false;
ctx.renderOfficialHoldBadge({ official_held: 3 });
assert.ok(badge.className.includes('off'), '关闭态徽标应为 off');
assert.ok(badge.textContent.includes('未启用'), '关闭态文案: ' + badge.textContent);
console.log('official hold badge passed');`
	path := filepath.Join(t.TempDir(), "offhold-badge.cjs")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path, "app.js").CombinedOutput(); err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
}
