package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
)

// 覆盖矩阵 UI-VER-01：overview 透出的 ui_version 必须等于 index.html 注入的 app.js 指纹。
// 编号 UI-VER-01 | 场景 overview 版本与页面脚本版本同源 | 输入 服务端 overview 响应 |
// 预期 ui_version == fingerprint(appJS) 且 == HTML 中 ?v=16位hex | 实际 见断言 | 覆盖目标 版本漂移检测
func TestOverviewUIVersionMatchesEmbeddedFingerprint(t *testing.T) {
	p := pool.New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "u1", Nickname: "U", AccessToken: "at"})
	pn := New(Config{Version: "test", Pool: p})
	rec := httptest.NewRecorder()
	pn.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panel/api/overview", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("overview code=%d", rec.Code)
	}
	var d struct {
		UIVersion string `json:"ui_version"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	want := fingerprint(appJS)
	if d.UIVersion != want {
		t.Fatalf("overview.ui_version=%q want %q", d.UIVersion, want)
	}
	html := string(indexHTML)
	if !strings.Contains(html, "app.js?v="+want+`"`) {
		t.Fatalf("index.html 注入的 app.js 指纹与 overview 不一致: want %q", want)
	}
}

// 覆盖矩阵 UI-VER-02：前端检测到版本漂移时显示刷新提示，版本相同/缺失时不提示。
// 编号 UI-VER-02 | 场景 版本一致/漂移/缺失 三态 | 输入 checkUIVersion 三段脚本 |
// 预期 仅漂移态插入提示条 | 实际 node 断言 | 覆盖目标 提示条触发条件
func TestAppJSUIVersionDriftBanner(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	script := `const fs=require('fs'),vm=require('vm'),assert=require('assert');
const src=fs.readFileSync(process.argv[2],'utf8');
const start=src.indexOf('const UI_VERSION ='), end=src.indexOf('let refTimer');
assert.ok(start>=0&&end>start,'UI_VERSION block not found');
function makeCtx(fp){
  const created=[], byId={};
  const body={appendChild:n=>created.push(n)};
  const doc={querySelector:s=>fp?{src:'http://x/app.js?v='+fp}:null,
    createElement:()=>({innerHTML:'',className:''}),
    getElementById:id=>(byId[id]||null), body};
  const ctx={document:doc, console, location:{reload(){ctx.__reloaded=true}}};
  ctx.__created=created; ctx.__byId=byId;
  vm.createContext(ctx);
  vm.runInContext(src.slice(start,end)+'\nthis.UI_VERSION=UI_VERSION;this.checkUIVersion=checkUIVersion;',ctx);
  return ctx;
}
// 一致：不插条
let c=makeCtx('1111111111111111');
c.checkUIVersion({ui_version:'1111111111111111'});
assert.equal(c.__created.length,0,'same version must not show banner');
// 缺失 ui_version：不插条（零回归）
c=makeCtx('1111111111111111');
c.checkUIVersion({});
assert.equal(c.__created.length,0,'missing ui_version must not show banner');
// 漂移：插条一次，且重复调用不重复插
c=makeCtx('1111111111111111');
c.checkUIVersion({ui_version:'2222222222222222'});
assert.equal(c.__created.length,1,'drift must show banner once');
c.checkUIVersion({ui_version:'2222222222222222'});
assert.equal(c.__created.length,1,'drift banner must be idempotent');
assert.ok(c.__created[0].innerHTML.includes('立即刷新'),'banner has reload button');
// document 桩取不到脚本（UI_VERSION=''）：跳过检测不抛异常
c=makeCtx('');
c.checkUIVersion({ui_version:'2222222222222222'});
assert.equal(c.__created.length,0,'empty UI_VERSION must skip detection');
console.log('ui version drift banner passed');`
	path := filepath.Join(t.TempDir(), "uiver.cjs")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path, "app.js").CombinedOutput(); err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
}
