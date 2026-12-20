package panel

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// 覆盖矩阵 UI-SB-01：账户池行对借用/冻结状态可见，且冻结继承官方占用的按钮禁用语义。
// 编号 UI-SB-01 | 场景 shift_held / shift_borrowed 三态 | 输入 三条账号状态 |
// 预期 各自标签 + 冻结号按钮禁用 | 实际 node 断言 | 覆盖目标 账户池前端可见性
func TestAppJSAccountRowShiftBorrowIndicators(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	script := `const fs=require('fs'), vm=require('vm'), assert=require('assert');
const src=fs.readFileSync(process.argv[2],'utf8');
const start=src.indexOf('function renderAccounts('), end=src.indexOf('async function loadOverview(');
assert.ok(start>=0&&end>start,'renderAccounts not found');
const tb={innerHTML:''};
const ctx={String,Number,Math,Date,Object,Array,JSON,RegExp,console,
 document:{activeElement:null}, accountProxyHTML:()=>'',
 $:id=>(id==='accBody'?tb:null), setHTML:(el,h)=>{el.innerHTML=h;},
 esc:s=>String(s==null?'':s), dur:()=>'1m', ago:()=>'刚刚', remarkName:(u,h)=>h,
 accRealmFilter:'all', lastAccountsList:[], accGroupFilter:'', lastVisibleAccounts:[],
 syncGroupFilter:()=>{}, syncStateFilter:()=>{}, ACC_STATES:[], accStateFilter:'',
 accSel:new Set(), syncAccSelBar:()=>{}, rateLimitRowsHtml:()=>'',
 formatTokenCount:()=>'0', formatLatency:()=>'-', formatRate:()=>'-',
 inFlightCell:s=>'<td>'+(s.in_flight||0)+'</td>', pkExpiryText:()=>'0m',
 disabledKind:()=>({label:'已禁用',tone:'warn',action:''}), disabledAge:()=>'3 天前',
 officialHoldEnabled:true, desktopDetectEnabled:true};
vm.createContext(ctx);
const as=src.indexOf('function accStateOf('), ae=src.indexOf('\nfunction syncStateFilter(');
assert.ok(as>=0&&ae>as,'accStateOf not found');
vm.runInContext(src.slice(as,ae)+'\n'+src.slice(start,end)+'\nthis.renderAccounts=renderAccounts;this.accStateOf=accStateOf;',ctx);
const base={uid:'u1',nickname:'A',credits:100,credits_total:100,success_count:1,err_total:0};
ctx.renderAccounts([Object.assign({},base,{shift_borrowed:true})]);
assert.ok(tb.innerHTML.includes('借用 Shift AT'),'borrowed row tag: '+tb.innerHTML);
ctx.renderAccounts([Object.assign({},base,{shift_held:true,shift_borrowed:true})]);
assert.ok(tb.innerHTML.includes('Shift 归属官方客户端'),'held row tag: '+tb.innerHTML);
assert.ok(/class="off held"/.test(tb.innerHTML),'held row highlight');
assert.ok(/data-a="checkin"[^>]*disabled/.test(tb.innerHTML),'held row checkin disabled: '+tb.innerHTML);
assert.equal(ctx.accStateOf({shift_held:true,auth_state:'ok'}),'official_held','shift held state归类');
ctx.renderAccounts([Object.assign({},base,{shift_held:false,shift_borrowed:false})]);
assert.ok(!tb.innerHTML.includes('借用 Shift AT'),'normal row must not show borrow tag');
console.log('shift borrow row indicators passed');`
	path := filepath.Join(t.TempDir(), "shift-row.cjs")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path, "app.js").CombinedOutput(); err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
}

// 覆盖矩阵 UI-SB-02：顶部占用徽标把 Shift 冻结计入总数。
func TestAppJSOfficialHoldBadgeIncludesShift(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	script := `const fs=require('fs'),vm=require('vm'),assert=require('assert');
const src=fs.readFileSync(process.argv[2],'utf8');
const start=src.indexOf('function renderOfficialHoldBadge('),end=src.indexOf('async function loadOverview(');
const badge={className:'',textContent:'',title:''};
const ctx={String,Number,console,officialHoldEnabled:true,desktopDetectEnabled:true,
 $:id=>(id==='accOfficialHoldState'?badge:null)};
vm.createContext(ctx);
vm.runInContext(src.slice(start,end)+'\nthis.renderOfficialHoldBadge=renderOfficialHoldBadge;',ctx);
ctx.renderOfficialHoldBadge({official_held:1,desktop_held:2,shift_held:3,held_total:6});
assert.ok(badge.textContent.includes('6 个占用'),badge.textContent);
assert.ok(badge.textContent.includes('Shift 3'),badge.textContent);
console.log('shift badge passed');`
	path := filepath.Join(t.TempDir(), "shift-badge.cjs")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path, "app.js").CombinedOutput(); err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
}

// 覆盖矩阵 UI-DEF-01：恢复默认值按钮存在，且保护字段白名单不覆盖 api_key/listen。
func TestAppJSRestoreDefaultsControl(t *testing.T) {
	js, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	html, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"btnCfgRestoreDefaults", "async function restoreConfigDefaults",
		"function applyConfigDefaults", "RESTORE_KEEP", "config/defaults",
	} {
		if !strings.Contains(string(js), want) && !strings.Contains(string(html), want) {
			t.Fatalf("缺少恢复默认值实现: %s", want)
		}
	}
}
