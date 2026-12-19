package panel

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TC-UI1 配置页必须把官方客户端占用冻结作为高亮安全项展示，且说明足够详细：
// 风险、冻结范围、三端路径、进程门控、纯内存、默认开启、需重启都要写清楚。
func TestDesktopDetectConfigUIVisibleAndDocumented(t *testing.T) {
	htmlBytes, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(htmlBytes)
	for _, s := range []string{
		`class="box cfg-critical"`,
		`name="desktop_detect_enabled"`,
		`name="desktop_detect_interval_seconds"`,
		`name="desktop_detect_auth_file"`,
		`name="desktop_detect_proc_match"`,
		`name="refresh_owner_gate_enabled"`,
		`name="refresh_owner_gate_shift_dir"`,
		`token family revoke`,
		`默认开启`,
		`改动需重启生效`,
		`多点激活`,
		`已发出的 SSE 流不强杀，后续请求一律拒发`,
		`首轮检测失败时全池暂停`,
		`纯内存`,
		`pgrep`,
		`tasklist`,
		`CodeBuddyExtension`,
		`LOCALAPPDATA`,
		`XDG_CONFIG_HOME`,
	} {
		if !strings.Contains(html, s) {
			t.Errorf("配置页缺少必需元素/说明 %q", s)
		}
	}
	// 高亮样式必须存在，否则 cfg-critical 只是空类。
	for _, s := range []string{`.box.cfg-critical {`, `.cfg-alert {`} {
		if !strings.Contains(html, s) {
			t.Errorf("高亮样式缺失 %q", s)
		}
	}
}

// TC-UI2 四个字段必须进入 CFG_MAP（否则保存被静默丢弃），两个路径覆盖
// 字段必须可清空（否则清空后旧值留在 config.json，用户以为已恢复默认）。
func TestDesktopDetectConfigMapping(t *testing.T) {
	jsBytes, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(jsBytes)
	for _, s := range []string{
		`desktop_detect_enabled: ['pool', 'desktop_detect', 'enabled']`,
		`desktop_detect_interval_seconds: ['pool', 'desktop_detect', 'interval_seconds']`,
		`desktop_detect_auth_file: ['pool', 'desktop_detect', 'auth_file']`,
		`desktop_detect_proc_match: ['pool', 'desktop_detect', 'proc_match']`,
		`'desktop_detect_auth_file', 'desktop_detect_proc_match'`,
		`refresh_owner_gate_enabled: ['pool', 'refresh_owner_gate', 'enabled']`,
		`refresh_owner_gate_shift_dir: ['pool', 'refresh_owner_gate', 'shift_dir']`,
		`'refresh_owner_gate_shift_dir'`,
	} {
		if !strings.Contains(js, s) {
			t.Errorf("app.js 缺少映射/清空语义 %q", s)
		}
	}
}

// TC-UI3 collectConfig 逐实例验证：开关 false、周期 20、两个覆盖字段清空=true 照发。
func TestAppJSCollectConfigDesktopDetect(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; collectConfig test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('const CFG_MAP');
const end = src.indexOf('/* Go 时长字段即时校验');
if (start < 0 || end < 0 || end < start) throw new Error('collectConfig region not found');
const mk = (type, value, checked) => ({ type, value, checked: !!checked });
const cfgForm = { elements: {
  desktop_detect_enabled: mk('checkbox', 'on', false),
  desktop_detect_interval_seconds: mk('number', '20'),
  desktop_detect_auth_file: mk('text', ''),
  desktop_detect_proc_match: mk('text', ''),
}};
const ctx = {
  Date, Number, String, Math, Map, Array, Object, isNaN, URLSearchParams, Set,
  document: { getElementById: id => (id === 'cfgForm' ? cfgForm : null) },
  $: id => (id === 'cfgForm' ? cfgForm : null),
};
vm.createContext(ctx);
vm.runInContext("'use strict';\n" + src.slice(start, end) + '\nthis.collectConfig = collectConfig;', ctx);
process.stdout.write(JSON.stringify(ctx.collectConfig().pool.desktop_detect));`
	path := filepath.Join(t.TempDir(), "collect-desktop.cjs")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, path, "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("collectConfig node test failed: %v\n%s", err, out)
	}
	want := `{"enabled":false,"interval_seconds":20,"auth_file":"","proc_match":""}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("collectConfig=%s want %s", strings.TrimSpace(string(out)), want)
	}
}

// TC-UI4 刷新前 owner 闸门字段逐实例验证：关闭开关 + 清空目录必须照发。
func TestAppJSCollectConfigRefreshOwnerGate(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; collectConfig test skipped")
	}
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('const CFG_MAP');
const end = src.indexOf('/* Go 时长字段即时校验');
if (start < 0 || end < 0 || end < start) throw new Error('collectConfig region not found');
const mk = (type, value, checked) => ({ type, value, checked: !!checked });
const cfgForm = { elements: {
  refresh_owner_gate_enabled: mk('checkbox', 'on', false),
  refresh_owner_gate_shift_dir: mk('text', ''),
}};
const ctx = {
  Date, Number, String, Math, Map, Array, Object, isNaN, URLSearchParams, Set,
  document: { getElementById: id => (id === 'cfgForm' ? cfgForm : null) },
  $: id => (id === 'cfgForm' ? cfgForm : null),
};
vm.createContext(ctx);
vm.runInContext("'use strict';\n" + src.slice(start, end) + '\nthis.collectConfig = collectConfig;', ctx);
process.stdout.write(JSON.stringify(ctx.collectConfig().pool.refresh_owner_gate));`
	path := filepath.Join(t.TempDir(), "collect-owner-gate.cjs")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, path, "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("collectConfig node test failed: %v\n%s", err, out)
	}
	want := `{"enabled":false,"shift_dir":""}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("collectConfig=%s want %s", strings.TrimSpace(string(out)), want)
	}
}
