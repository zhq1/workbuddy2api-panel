package panel

import (
	"encoding/json"
	"os"
	"os/exec"
	"testing"
)

// TestAccountsHeldButtonsDisabled 占用号的签到/余额/任务/探活必须渲染为 disabled，
// 避免点了后端回 423「白干活」。逐实例覆盖：空闲行、手动占用、自动冻结；
// 强制按钮「解除占用」不能被禁用，否则用户无法恢复。
func TestAccountsHeldButtonsDisabled(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; skipped")
	}
	script := `const fs = require('fs'), vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const s = src.indexOf('function renderAccounts(list) {');
const e = src.indexOf('// renderModelLocks');
if (s < 0 || e < 0) throw new Error('renderAccounts block not found');
const stubs = {
  document: { activeElement: null },
  accRealmFilter: 'all', accGroupFilter: '', lastVisibleAccounts: [], syncGroupFilter: () => {}, syncStateFilter: () => {}, ACC_STATES: [], accStateFilter: '',
  accSel: new Set(), syncAccSelBar: () => {}, officialHoldEnabled: true,
  esc: x => String(x == null ? '' : x),
  remarkName: (uid, name) => name,
  rateLimitRowsHtml: () => '',
  disabledKind: () => null, disabledAge: () => '',
  ago: () => '刚刚', dur: () => '1m',
  formatTokenCount: () => '0', formatLatency: () => '-', formatRate: () => '-',
  inFlightCell: s => '<td>' + (s.in_flight || 0) + '</td>', pkExpiryText: () => '0m',
  accountProxyHTML: () => '',
  els: {},
};
const el = k => (stubs.els[k] = stubs.els[k] || { textContent: '', value: '', innerHTML: '', querySelectorAll: () => [] });
Object.assign(stubs, { $: el, setHTML: (node, html) => { node.innerHTML = html; } });
vm.createContext(stubs);
vm.runInContext('let lastAccountsList = []; let accRealmFilter = "all";\n' + src.slice(s, e) +
  '\nthis.render = renderAccounts;', stubs);

const acct = (uid, extra) => Object.assign({
  uid, nickname: uid, realm: 'cn', credits: 100, credits_total: 200,
  success_count: 1, err_total: 0, in_flight: 0,
}, extra || {});
function buttons(html) {
  const out = [];
  const re = /<button[^>]*data-a="([^"]+)"[^>]*>/g;
  let m;
  while ((m = re.exec(html))) out.push({ act: m[1], disabled: /\sdisabled(\s|>)/.test(m[0]) });
  return out;
}
const out = {};
stubs.render([acct('free')]);
out.free = buttons(el('accBody').innerHTML);
stubs.render([acct('manual', { official_held: true })]);
out.manual = buttons(el('accBody').innerHTML);
stubs.render([acct('auto', { desktop_held: true })]);
out.auto = buttons(el('accBody').innerHTML);
process.stdout.write(JSON.stringify(out));`

	f, err := os.CreateTemp(t.TempDir(), "heldbtn-*.cjs")
	if err != nil {
		t.Fatalf("temp file: %v", err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatalf("write script: %v", err)
	}
	f.Close()

	out, err := exec.Command(node, f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("node failed: %v\n%s", err, out)
	}
	type btn struct {
		Act      string `json:"act"`
		Disabled bool   `json:"disabled"`
	}
	var got struct {
		Free   []btn `json:"free"`
		Manual []btn `json:"manual"`
		Auto   []btn `json:"auto"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("bad json: %v\n%s", err, out)
	}

	upstream := map[string]bool{"checkin": true, "balance": true, "tasks": true, "probe_ban": true}
	for name, row := range map[string][]btn{"手动占用": got.Manual, "自动冻结": got.Auto} {
		for act, isUpstream := range upstream {
			if !isUpstream {
				continue
			}
			var b *btn
			for i := range row {
				if row[i].Act == act {
					b = &row[i]
				}
			}
			if b == nil {
				continue // 企业版/API Key 行本就不渲染签到/任务，属合法
			}
			if !b.Disabled {
				t.Errorf("%s 行的「%s」按钮必须 disabled", name, act)
			}
		}
	}
	// 空闲行的签到/余额/任务不得被禁用
	for _, b := range got.Free {
		if upstream[b.Act] && b.Disabled {
			t.Errorf("空闲行的「%s」按钮不该被禁用", b.Act)
		}
	}
	// 手动占用行必须有「解除」按钮，且不能被禁用（否则无法恢复）
	foundUnhold := false
	for _, b := range got.Manual {
		if b.Act == "unhold" {
			foundUnhold = true
			if b.Disabled {
				t.Error("手动占用行的「解除」按钮不得禁用")
			}
		}
	}
	if !foundUnhold {
		t.Error("手动占用行缺少「解除」按钮")
	}
}
