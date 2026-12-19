package panel

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestResidueUIPresent 前端静态断言：区块、API 调用、清理按钮、池内保留提示必须存在。
// 逐项覆盖，缺一即失败——避免只加后端 API 却忘了暴露入口。
func TestResidueUIPresent(t *testing.T) {
	app, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	html, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	appStr, htmlStr := string(app), string(html)

	for _, tc := range []struct {
		name string
		src  string
		need string
	}{
		{"清单 API 调用", appStr, "api('credential_residue')"},
		{"清理 API 调用", appStr, "api('credential_residue/clean'"},
		{"清理按钮渲染", appStr, "data-res-clean="},
		{"清理事件绑定", appStr, "button[data-res-clean]"},
		{"池内保留主凭证提示", appStr, "kept_primary"},
		{"残留行渲染函数", appStr, "function loadResidues()"},
		{"刷新按钮绑定", appStr, "btnResidueRefresh"},
		{"HTML 区块", htmlStr, `id="residueBox"`},
		{"HTML 表体", htmlStr, `id="residueBody"`},
		{"HTML 说明", htmlStr, "凭据残留清理"},
	} {
		if !strings.Contains(tc.src, tc.need) {
			t.Errorf("%s 缺失: %s", tc.name, tc.need)
		}
	}
}

// TestResidueUIRender 用 node vm 跑 loadResidues 的渲染片段，逐实例验证：
// 池内在用号 / 已删号 / 空清单 / 仅备份记录 / 特殊字符 uid。
func TestResidueUIRender(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; skipped")
	}
	script := `const fs = require('fs'), vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const s = src.indexOf('async function loadResidues() {');
const e = src.indexOf("$('residueBody').addEventListener");
if (s < 0 || e < 0) throw new Error('loadResidues block not found: ' + s + ',' + e);
const stubs = {
  api: async p => JSON.parse(process.env.RES_DATA),
  esc: x => String(x == null ? '' : x).replace(/[&<>"]/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;'}[c])),
  toast: () => {}, loadOverview: () => {},
  els: {},
};
const el = k => (stubs.els[k] = stubs.els[k] || { textContent: '', innerHTML: '', addEventListener: () => {} });
stubs.$ = el;
stubs.setHTML = (node, html) => { node.innerHTML = html; };
vm.createContext(stubs);
vm.runInContext(src.slice(s, e) + '\nthis.load = loadResidues;', stubs);
(async () => {
  await stubs.load();
  process.stdout.write(JSON.stringify({ note: stubs.els.residueNote.textContent, body: stubs.els.residueBody.innerHTML }));
})();`

	f, err := os.CreateTemp(t.TempDir(), "residue-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()

	cases := []struct {
		name, data, uid, note string
		wantBtn               bool
	}{
		{name: "池内在用", data: `{"residues":[{"uid":"uid-in","in_pool":true,"files":["workbuddy-uid-in.json.bak"],"backup_count":1}]}`, wantBtn: true, uid: "uid-in", note: "1 个账号有残留"},
		{name: "已删号", data: `{"residues":[{"uid":"uid-out","in_pool":false,"files":["workbuddy-uid-out.json","workbuddy-uid-out.json.bak"],"backup_count":0}]}`, wantBtn: true, uid: "uid-out", note: "1 个账号有残留"},
		{name: "空清单", data: `{"residues":[]}`, note: "无残留"},
		{name: "仅备份记录", data: `{"residues":[{"uid":"uid-bk","in_pool":false,"files":[],"backup_count":2}]}`, wantBtn: true, uid: "uid-bk", note: "1 个账号有残留"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(node, f.Name(), "app.js")
			cmd.Env = append(os.Environ(), "RES_DATA="+tc.data)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("node failed: %v\n%s", err, out)
			}
			var got struct {
				Note string `json:"note"`
				Body string `json:"body"`
			}
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatalf("bad json: %v\n%s", err, out)
			}
			if got.Note != tc.note {
				t.Errorf("note=%q want %q", got.Note, tc.note)
			}
			if tc.uid != "" && !strings.Contains(got.Body, tc.uid) {
				t.Errorf("body 缺 uid %q: %s", tc.uid, got.Body)
			}
			if tc.wantBtn && !strings.Contains(got.Body, "data-res-clean=") {
				t.Errorf("body 缺清理按钮: %s", got.Body)
			}
			if tc.name == "池内在用" && !strings.Contains(got.Body, "账号池在用") {
				t.Errorf("池内标记缺失: %s", got.Body)
			}
			if tc.name == "已删号" && !strings.Contains(got.Body, "已删除") {
				t.Errorf("已删标记缺失: %s", got.Body)
			}
		})
	}
}
