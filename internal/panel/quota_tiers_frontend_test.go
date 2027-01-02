package panel

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Q-01~12：四档配色按 0/20/50 切分；逐边界与两处展示点均独立断言。
func TestQuotaChipsFourTiersAndSlots(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function quotaTierOf(');
const end = src.indexOf('// 用量单位制', start);
if (start < 0 || end < 0) throw new Error('quota slice not found');
const ctx = {
  Date, Number, String, Math, Array,
  esc: s => String(s == null ? '' : s).replace(/&/g, '&amp;').replace(/"/g, '&quot;'),
  fmtLocalDateTime: v => 'T' + v,
};
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.quotaTierOf = quotaTierOf; this.quotaShortModel = quotaShortModel; this.quotaChipsHTML = quotaChipsHTML;', ctx);
const boundaries = [100, 50, 49, 20, 19, 1, 0, -5, 150];
const tiers = boundaries.map(n => ({n, tier: ctx.quotaTierOf(n)}));
const rows = boundaries.map(n => ({model: 'm' + n, remaining_percent: n}));
const html = ctx.quotaChipsHTML(rows, 0);
const empty = ctx.quotaChipsHTML([], 0) + '|' + ctx.quotaChipsHTML(null, 0);
const longModel = ctx.quotaShortModel('unknown-super-long-model-identifier-99999999');
const known = ['deepseek-v4.1-flash', 'glm-5.3-flash', 'hy4.1-flash', 'kimi-k3.2-flash', 'minimax-m4'].map(m => ctx.quotaShortModel(m));
process.stdout.write(JSON.stringify({
  tiers, html, empty, longModel, known,
  slots: (src.match(/rateLimitRowsHtml\(s\.rate_limited_models, Date\.now\(\), s\.realm, s\.shift_display && s\.shift_display\.quota\)/g) || []).length,
  css: fs.readFileSync(process.argv[3], 'utf8'),
}));`
	path := filepath.Join(t.TempDir(), "quota-tiers.cjs")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, path, "app.js", "index.html").CombinedOutput()
	if err != nil {
		t.Fatalf("node test failed: %v\n%s", err, out)
	}
	// 解析 JSON（只看 tiers / empty / longModel / known / slots / html 存在性，CSS 单独断言）
	s := string(out)
	for _, want := range []string{
		`"n":100,"tier":"plenty"`, `"n":50,"tier":"plenty"`,
		`"n":49,"tier":"low"`, `"n":20,"tier":"low"`,
		`"n":19,"tier":"critical"`, `"n":1,"tier":"critical"`,
		`"n":0,"tier":"empty"`, `"n":-5,"tier":"empty"`, `"n":150,"tier":"plenty"`,
		`"empty":"|"`, `"slots":2`,
		`quota-chip empty`, `quota-chip critical`, `quota-chip low`, `quota-chip plenty`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("expected %s in output", want)
		}
	}
	for _, cls := range []string{
		".quota-chip.plenty", ".quota-chip.low", ".quota-chip.critical", ".quota-chip.empty",
		"background: var(--bad); color: var(--bg)", "background: var(--warn); color: var(--bg)",
	} {
		if !strings.Contains(s, strings.ReplaceAll(cls, `"`, `\"`)) {
			t.Errorf("css missing %q", cls)
		}
	}
	if !strings.Contains(s, `"longModel":"unknown-super-lon…"`) {
		t.Errorf("long model must truncate to 18 chars: %s", s)
	}
	for _, want := range []string{`"DS V4.1"`, `"GLM 5.3"`, `"HY 4.1"`, `"Kimi K3.2"`, `"MiniMax M4"`} {
		if !strings.Contains(s, want) {
			t.Errorf("short model missing %s", want)
		}
	}
}

// 静态核对：两处展示点都消费 quotaChipsHTML，账户 tooltip 保留完整明细。
func TestQuotaChipsStaticWiring(t *testing.T) {
	js, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(js)
	for _, want := range []string{
		"rateLimitRowsHtml(s.rate_limited_models, Date.now(), s.realm, s.shift_display && s.shift_display.quota);",
		"credTip += '\\n官方额度（' + quotaSrc + '）：\\n' + quotaLines.join('\\n');",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("app.js missing %q", want)
		}
	}
}
