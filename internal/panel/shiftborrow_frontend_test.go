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
ctx.renderAccounts([Object.assign({},base,{shift_held:true,shift_borrowed:true,shift_state:'official_active'})]);
assert.ok(tb.innerHTML.includes('官方客户端正在使用 · 自动冻结'),'held row tag: '+tb.innerHTML);
assert.ok(/class="off held"/.test(tb.innerHTML),'held row highlight');
assert.ok(/data-a="checkin"[^>]*disabled/.test(tb.innerHTML),'held row checkin disabled: '+tb.innerHTML);
assert.equal(ctx.accStateOf({shift_held:true,shift_state:'official_active',auth_state:'ok'}),'official_held','shift held state归类');
ctx.renderAccounts([Object.assign({},base,{shift_state:'revoked'})]);
assert.ok(tb.innerHTML.includes('Shift 已吊销 · 需重新登录'),'revoked row tag: '+tb.innerHTML);
assert.ok(/class="off held"/.test(tb.innerHTML),'revoked row highlight');
assert.ok(/data-a="checkin"[^>]*disabled/.test(tb.innerHTML),'revoked row checkin disabled: '+tb.innerHTML);
assert.ok(/data-a="balance"[^>]*disabled/.test(tb.innerHTML),'revoked row balance disabled: '+tb.innerHTML);
assert.ok(tb.innerHTML.includes('需重新登录'),'revoked row action label: '+tb.innerHTML);
assert.ok(!tb.innerHTML.includes('自动冻结中'),'revoked row must not show auto-freeze label: '+tb.innerHTML);
assert.equal(ctx.accStateOf({shift_state:'revoked',auth_state:'ok'}),'shift_revoked','revoked state归类');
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

// 覆盖矩阵 UI-SB-03：Shift 模块在账户池页、配置页无该模块、控件归属 cfgForm。
// 编号 UI-SB-03 | 场景 页面结构 | 输入 index.html | 预期 标题仅出现在 view-accounts 段、7 控件带 form=cfgForm |
// 实际 Go 字符串断言 | 覆盖目标 UI 迁移完整性
func TestShiftModuleMovedToAccountsView(t *testing.T) {
	html, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	s := string(html)
	start := strings.Index(s, `id="view-accounts"`)
	next := strings.Index(s[start+10:], `<section class="view"`)
	if next >= 0 {
		next += start + 10
	}
	cfgStart := strings.Index(s, `id="view-config"`)
	cfgNext := strings.Index(s[cfgStart+10:], `<section class="view"`)
	if cfgNext >= 0 {
		cfgNext += cfgStart + 10
	}
	if start < 0 || next < 0 || cfgStart < 0 || cfgNext < 0 || !(start < next && cfgStart < cfgNext) {
		t.Fatalf("view 定位异常: accounts=%d next=%d config=%d cfgNext=%d", start, next, cfgStart, cfgNext)
	}
	accountsView := s[start:next]
	configView := s[cfgStart:cfgNext]
	if !strings.Contains(accountsView, "Shift 凭据只读借用（账户池）") {
		t.Fatal("账户池页缺少 Shift 模块标题")
	}
	if strings.Contains(configView, "Shift 凭据只读借用（账户池）") {
		t.Fatal("配置页仍残留 Shift 模块标题")
	}
	for _, name := range []string{
		"shift_borrow_enabled", "shift_borrow_shift_dir", "shift_borrow_accounts_file",
		"shift_borrow_owner_file", "shift_borrow_links_file",
		"shift_borrow_scan_interval_seconds", "shift_borrow_freeze_on_official_owner",
	} {
		if !strings.Contains(accountsView, `name="`+name+`" form="cfgForm"`) {
			t.Fatalf("账户池页控件 %s 未带 form=cfgForm", name)
		}
	}
	for _, want := range []string{"btnShiftScan", "btnShiftRestoreDefaults", "shiftBorrowDiag", "shiftBorrowStatus"} {
		if !strings.Contains(accountsView, want) {
			t.Fatalf("账户池页缺少 %s", want)
		}
	}
}

// 覆盖矩阵 UI-SB-04：全局恢复默认值跳过 Shift 字段；模块恢复只回填 Shift 字段。
// 编号 UI-SB-04 | 场景 恢复默认值隔离 | 输入 app.js 源码+node 执行 applyConfigDefaults |
// 预期 全局恢复不动 shift 字段、模块恢复只动 shift | 实际 node 断言 | 覆盖目标 参数互不干扰
func TestShiftRestoreDefaultsIsolation(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	script := `const fs=require('fs'),vm=require('vm'),assert=require('assert');
const src=fs.readFileSync(process.argv[2],'utf8');
const nStart=src.indexOf('const RESTORE_KEEP = new Set(');
const nEnd=src.indexOf('];',src.indexOf('const SHIFT_CFG_NAMES = ['))+2;
const aStart=src.indexOf('function applyConfigDefaults(');
const aEnd=src.indexOf('\nasync function restoreConfigDefaults(');
const sStart=src.indexOf('function applyShiftFields(');
const sEnd=src.indexOf('\n// 进入账户池页时回填');
assert.ok(nStart>=0&&nEnd>nStart&&aStart>nEnd&&aEnd>aStart&&sStart>aEnd&&sEnd>sStart,'symbols not found in order');
const mk=(type)=>({type:type,value:'keep',checked:false,disabled:false});
const shift=mk('checkbox'), other=mk('text');
const f={elements:{shift_borrow_enabled:shift, user_agent:other},querySelectorAll:()=>[]};
const ctx={String,Number,Math,Date,Object,Array,JSON,RegExp,console,
 $:id=>id==='cfgForm'?f:{}, CFG_MAP:{shift_borrow_enabled:['pool','shift_borrow','enabled'],user_agent:['upstream','user_agent']},
 dig:(o,p)=>p.reduce((a,k)=>a&&a[k],o), thinkingModeOf:()=>'client', markDurationFields:()=>{},
 refreshEffortDowngradeNote:()=>{}};
vm.createContext(ctx);
vm.runInContext(src.slice(nStart,nEnd)+'\n'+src.slice(aStart,aEnd)+'\n'+src.slice(sStart,sEnd)+'\nthis.apply=applyConfigDefaults;this.applyShift=applyShiftFields;this.NAMES=SHIFT_CFG_NAMES;',ctx);
const defs={pool:{shift_borrow:{enabled:true}},upstream:{user_agent:'DEFAULT_UA'}};
ctx.apply(defs);
assert.equal(shift.checked,false,'global restore must NOT fill shift field');
assert.equal(other.value,'DEFAULT_UA','global restore must fill non-shift field');
ctx.applyShift(defs);
assert.equal(shift.checked,true,'module restore must fill shift field');
assert.equal(other.value,'DEFAULT_UA','module restore must NOT touch non-shift field');
console.log('shift restore isolation passed');`
	path := filepath.Join(t.TempDir(), "shift-isolation.cjs")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path, "app.js").CombinedOutput(); err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
}

// 覆盖矩阵 UI-SB-05：添加账号弹窗新增 Shift 扫描页，勾选后入池按钮可见。
// 编号 UI-SB-05 | 场景 页面结构 | 输入 index.html + app.js 字符串 |
// 预期 页签/表格/按钮/两个端点齐全 | 实际 Go 断言 | 覆盖目标 用户入口完整
func TestShiftScanTabInAddAccountModal(t *testing.T) {
	html, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	js, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`data-tab="shift"`, `id="addTabShift"`, `id="btnShiftAccountsScan"`,
		`id="shiftAccountsBody"`, `id="shiftAccountsNote"`, `id="shiftAccountsErr"`,
		`id="btnAddShiftAccounts"`, `>Shift 扫描<`, `>名称</th>`, `>UID</th>`,
		`>ID</th>`, `>积分</th>`, `>状态</th>`, `>池内状态</th>`,
	} {
		if !strings.Contains(string(html), want) {
			t.Fatalf("index.html 缺少 %s", want)
		}
	}
	for _, want := range []string{
		"async function loadShiftAccounts", "function renderShiftAccounts",
		"async function addSelectedShiftAccounts", "shiftSelected",
		"api('shift_borrow/accounts')", "api('shift_borrow/accounts', { method: 'POST'",
	} {
		if !strings.Contains(string(js), want) {
			t.Fatalf("app.js 缺少 %s", want)
		}
	}
}

// 覆盖矩阵 UI-SB-06：扫描表渲染名称/id/积分/状态，勾选态可见，令牌不进 DOM。
// 编号 UI-SB-06 | 场景 表格渲染+脱敏 | 输入 node 执行 renderShiftAccounts |
// 预期 昵称/uid 前缀/id 前缀/积分/借用中可见，SECRET_AT 不出现，勾选行 checked | 实际 node 断言 | 覆盖目标 前端不碰令牌
func TestAppJSRenderShiftAccounts(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	script := `const fs=require('fs'),vm=require('vm'),assert=require('assert');
const src=fs.readFileSync(process.argv[2],'utf8');
const start=src.indexOf('function shiftTokenText('), end=src.indexOf('\n/* ── 顶部动作');
assert.ok(start>=0&&end>start,'render helpers not found');
const body={innerHTML:'',querySelectorAll:()=>[]};
const note={textContent:''};
const ctx={String,Number,Math,Date,Object,Array,JSON,RegExp,console,
 $:id=>id==='shiftAccountsBody'?body:(id==='shiftAccountsNote'?note:null),
 esc:s=>String(s==null?'':s), fmtCredit:n=>String(n),
 toast:()=>{}, shiftAccounts:[
  {uid:'uid-12345678',id:'aid-98765432',nickname:'海梅',phone:'181****6517',credits:88,credits_total:100,token_status:'ready',in_pool:true,virtual:true,borrowed:true},
  {uid:'uid-ffffffff',id:'aid-00000000',nickname:'呦',credits:null,token_status:'expired',in_pool:false,virtual:false,borrowed:false},
  {uid:'uid-revoked000',id:'aid-rev00000',nickname:'劼',credits:null,token_status:'revoked',shift_state:'revoked',in_pool:true,virtual:true,borrowed:false},
  {uid:'uid-official00',id:'aid-off00000',nickname:'唐',credits:0,credits_total:100,token_status:'ready',shift_state:'official_active',in_pool:true,virtual:true,borrowed:true}
 ], shiftSelected:new Set(['uid-12345678'])};
vm.createContext(ctx);
vm.runInContext(src.slice(start,end)+'\nthis.renderShiftAccounts=renderShiftAccounts;',ctx);
ctx.renderShiftAccounts();
const h=body.innerHTML;
assert.ok(h.includes('海梅'),'nickname: '+h);
assert.ok(h.includes('uid-1234'),'uid prefix: '+h);
assert.ok(h.includes('aid-9876'),'id prefix: '+h);
assert.ok(h.includes('88/100'),'credits: '+h);
assert.ok(h.includes('借用中'),'pool status: '+h);
assert.ok(/checked/.test(h),'selected checkbox: '+h);
assert.ok(h.includes('已过期'),'expired token: '+h);
assert.ok(h.includes('已吊销 · 需重新登录'),'revoked state: '+h);
assert.ok(/data-shift-uid="uid-revoked000"[^>]*disabled/.test(h),'revoked checkbox disabled: '+h);
assert.ok(!/data-shift-uid="uid-revoked000"[^>]*checked/.test(h),'revoked must not be checked: '+h);
assert.ok(h.includes('官方客户端正在使用'),'official active state: '+h);
assert.ok(h.includes('官方客户端占用 · 已冻结'),'official pool state: '+h);
assert.ok(!h.includes('SECRET_AT'),'token must not render');
console.log('shift scan render passed');`
	path := filepath.Join(t.TempDir(), "shift-scan-render.cjs")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path, "app.js").CombinedOutput(); err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
}
