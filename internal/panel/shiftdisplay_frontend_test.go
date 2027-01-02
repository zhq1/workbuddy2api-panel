package panel

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// SD-11：账户行的限流 tooltip 必须显示 Shift 来源（「来自 WorkBuddy」），
// 并逐行验证：有 reason 显示、无 reason 不误显、禁用模型路径不受影响。
func TestRateLimitRowsHtmlShowsShiftSource(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const metaStart = src.indexOf('function rateLimitMeta(');
const metaEnd = src.indexOf('// disabledKind', metaStart);
const rowsStart = src.indexOf('function rateLimitRowsHtml(');
const rowsEnd = src.indexOf('// 用量单位制', rowsStart);
if (metaStart < 0 || metaEnd < 0 || rowsStart < 0 || rowsEnd < 0) throw new Error('slices not found');
const ctx = {
  Date, Number, String, Math,
  parseAPITime: v => (v ? Date.parse(v) : 0),
  fmtLocalDateTime: v => 'T' + v,
  dur: s => s + 's',
  esc: s => String(s == null ? '' : s).replace(/&/g, '&amp;').replace(/"/g, '&quot;'),
  fallbackTargetFor: () => null,
};
vm.createContext(ctx);
vm.runInContext(src.slice(metaStart, metaEnd) + '\n' + src.slice(rowsStart, rowsEnd) +
  '\nthis.rateLimitRowsHtml = rateLimitRowsHtml;', ctx);
const now = Date.now();
const reset = new Date(now + 5 * 3600 * 1000).toISOString();
const cases = [
  ['shift', [{model:'hy4flash',kind:'rate_limit',reason:'来自 WorkBuddy',reset_at:reset,until:reset}], true],
  ['local', [{model:'hy4-flash',kind:'rate_limit',reset_at:reset,until:reset}], false],
  ['unavailable', [{model:'hy3',kind:'model_unavailable',reason:'来自 WorkBuddy',reset_at:reset,until:reset}], true],
  ['empty', [], false],
];
const out = cases.map(([name, rows, wantReason]) => {
  const html = ctx.rateLimitRowsHtml(rows, now, 'cn');
  return { name, html, hasReason: html.includes('来自 WorkBuddy'), wantReason };
});
process.stdout.write(JSON.stringify(out));`
	path := filepath.Join(t.TempDir(), "rate-source.cjs")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, path, "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("node test failed: %v\n%s", err, out)
	}
	for _, want := range []string{`"name":"shift"`, `"name":"local"`, `"name":"unavailable"`, `"name":"empty"`} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("case %s missing: %s", want, out)
		}
	}
	if !strings.Contains(string(out), `"hasReason":true,"wantReason":true`) {
		t.Errorf("shift/unavailable rows must show reason: %s", out)
	}
	if !strings.Contains(string(out), `"hasReason":false,"wantReason":false`) {
		t.Errorf("local/empty rows must not show reason: %s", out)
	}
}

// SD-11b：账户行 tooltip 必须消费 shift_display，列出来源与凭据时间；
// 缺省时不得误显。纯展示，不改按钮行为。
func TestAccountRowConsumesShiftDisplay(t *testing.T) {
	js, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(js)
	for _, want := range []string{
		"if (s.shift_display)",
		"credTip += '\\n' + (sd.source || '来自 WorkBuddy')",
		"sd.expires_at",
		"sd.last_used_at",
		"sd.last_used_client",
		// P1：官方额度进度（Shift 在线取 Shift，离线面板自采），tooltip 逐模型展示。
		"Array.isArray(sd.quota) && sd.quota.length",
		"sd.quota_source === 'self' ? '面板自采' : 'Shift'",
		"剩余 ' + (Number(q.remaining_percent)",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("app.js missing %q", want)
		}
	}
}
