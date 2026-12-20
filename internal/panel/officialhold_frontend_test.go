package panel

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestAppJSAccountRowOfficialHeldBadgeAndButton 功能关闭态：账号行把 official_held
// 渲染成「官方客户端占用」标签 + 禁用的「占用中」按钮，且不再出现暂停/恢复按钮。
// 功能开启态的「标记/解除」按钮由 TestAppJSAccountRowOfficialHoldControls 覆盖。
func TestAppJSAccountRowOfficialHeldBadgeAndButton(t *testing.T) {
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
  accSel: new Set(), syncAccSelBar: () => {}, officialHoldEnabled: false,
  rateLimitRowsHtml: () => '', formatTokenCount: () => '0', formatLatency: () => '-', formatRate: () => '-',
  inFlightCell: s => '<td>' + (s.in_flight || 0) + '</td>', pkExpiryText: () => '0m',
  disabledKind: reason => { const r = String(reason||'').toLowerCase();
    if (/11140|banned|restricted|request illegal/.test(r)) return { label:'上游封禁', tone:'bad', action:'' };
    if (/12153/.test(r)) return { label:'登录失效', tone:'bad', action:'' };
    if (/401/.test(r)) return { label:'鉴权失败', tone:'warn', action:'' };
    if (/manual|手动/.test(r)) return { label:'手动禁用', tone:'warn', action:'' };
    return { label:'已禁用', tone:'warn', action:'' }; },
  disabledAge: () => '3 天前',
};
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.renderAccounts = renderAccounts;', ctx);
const base = { uid:'u1', nickname:'A', credits:100, credits_total:100, success_count:1, err_total:0 };
ctx.renderAccounts([Object.assign({}, base, { official_held: true })]);
assert.ok(tb.innerHTML.includes('官方客户端占用'), '应显示官方客户端占用标签: ' + tb.innerHTML);
assert.ok(tb.innerHTML.includes('占用中'), '应显示占用中按钮: ' + tb.innerHTML);
assert.ok(!tb.innerHTML.includes('data-a="pause"'), '占用号不该有暂停选号按钮');
assert.ok(!tb.innerHTML.includes('data-a="resume"'), '占用号不该有恢复选号按钮');
ctx.renderAccounts([Object.assign({}, base, { paused: true })]);
assert.ok(tb.innerHTML.includes('已暂停选号'), '暂停号仍应显示已暂停选号');
console.log('account row official_held render passed');`
	path := filepath.Join(t.TempDir(), "offhold.cjs")
	if err := os.WriteFile(path, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path, "app.js").CombinedOutput(); err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
}
