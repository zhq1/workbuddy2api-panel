package panel

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// SC-UI：配置页三个新字段逐实例映射 + collectConfig 输出验证。
func TestAppJSCollectConfigShiftCreditSnapshot(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('const CFG_MAP');
const end = src.indexOf('/* Go 时长字段即时校验');
if (start < 0 || end < 0 || end < start) throw new Error('collectConfig region not found');
const mk = (type, value, checked) => ({ type, value, checked: !!checked });
const cfgForm = { elements: {
  shift_borrow_credit_snapshot_enabled: mk('checkbox', 'on', false),
  shift_borrow_credit_snapshot_max_age_minutes: mk('number', '45'),
  shift_borrow_credit_snapshot_file: mk('text', '/tmp/custom.json'),
}};
const ctx = {
  Date, Number, String, Math, Map, Array, Object, isNaN, URLSearchParams, Set,
  document: { getElementById: id => (id === 'cfgForm' ? cfgForm : null) },
  $: id => (id === 'cfgForm' ? cfgForm : null),
};
vm.createContext(ctx);
vm.runInContext("'use strict';\n" + src.slice(start, end) + '\nthis.collectConfig = collectConfig;', ctx);
process.stdout.write(JSON.stringify(ctx.collectConfig().pool.shift_borrow));`
	path := filepath.Join(t.TempDir(), "collect-shift-credit.cjs")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, path, "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("collectConfig node test failed: %v\n%s", err, out)
	}
	got := strings.TrimSpace(string(out))
	for _, want := range []string{
		`"credit_snapshot_enabled":false`,
		`"credit_snapshot_max_age_minutes":45`,
		`"credit_snapshot_file":"/tmp/custom.json"`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("collectConfig=%s want contains %s", got, want)
		}
	}
	// HTML 三控件逐实例存在且属于 cfgForm。
	html, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"shift_borrow_credit_snapshot_enabled",
		"shift_borrow_credit_snapshot_max_age_minutes",
		"shift_borrow_credit_snapshot_file",
	} {
		if !strings.Contains(string(html), `name="`+name+`" form="cfgForm"`) {
			t.Fatalf("config control %s missing form=cfgForm", name)
		}
	}
}
