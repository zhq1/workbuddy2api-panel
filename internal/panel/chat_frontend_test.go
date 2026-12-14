package panel

// AI 对话视图前端闸门。app.js 经 go:embed 打进二进制、Go 编译器不检查其内容，
// 这里用 node 切片跑纯函数 + 检查 index.html 结构，把「改坏对话页」前移到 CI。
// 覆盖矩阵见实现块 app.js「AI 对话」段：SSE 帧解析、思考参数 off/档位互斥、
// 多模态 content 构造、DOM 控件与事件绑定、CSP 外链脚本约束。

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestChatViewDOMWired 钉住对话视图的控件、导航与事件绑定真实存在且自洽。
func TestChatViewDOMWired(t *testing.T) {
	src, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(src)
	for _, needle := range []string{
		"chat: 'AI 对话'",
		"if (v === 'chat') chatEnter();",
		"function chatEnter()",
		"function chatLoadModels()",
		"function chatApplyEfforts()",
		"function chatApplyThinking(",
		"function chatHandleFiles(",
		"function chatBuildContent(",
		"function chatSend()",
		"function chatParseSSE(",
		"$('chatSend').onclick = chatSend",
		"$('chatStop').onclick =",
		"$('chatModel').onchange = () => { chatApplyEfforts(); chatApplyContexts(); }",
		"function chatApplyContexts()",
		"function chatApplyExperts()",
		"function chatIsFree(",
		"body.context_window = Number(ctxSel.value)",
		"$('chatFileInput').onchange =",
	} {
		if !strings.Contains(js, needle) {
			t.Errorf("app.js 缺少对话视图片段: %s", needle)
		}
	}

	p := newTestPanel()
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest("GET", "/panel/", nil))
	html := rec.Body.String()
	// AI 对话导航项必须落在「模型与路由」分组，不在「概览与资源」。
	secModel := strings.Index(html, "模型与路由")
	secMonitor := strings.Index(html, "监控与配置")
	chatNav := strings.Index(html, `data-view="chat"`)
	if secModel < 0 || secMonitor < 0 || chatNav < 0 || !(chatNav > secModel && chatNav < secMonitor) {
		t.Errorf("AI 对话导航项应位于「模型与路由」分组内（secModel=%d chatNav=%d secMonitor=%d）", secModel, chatNav, secMonitor)
	}

	for _, needle := range []string{
		`id="view-chat"`,
		`data-view="chat"`,
		`id="chatModel"`,
		`id="chatExpert"`,
		`id="chatWeb"`,
		`id="chatHistory"`,
		`id="chatHistList"`,
		`id="chatNew"`,
		`id="chatClose"`,
		`id="chatCtx"`,
		`id="chatEffort"`,
		`id="chatFileInput"`,
		`id="chatMsgs"`,
		`id="chatInput"`,
		`id="chatSend"`,
		`id="chatStop"`,
		`id="chatClear"`,
	} {
		if !strings.Contains(html, needle) {
			t.Errorf("index.html 缺少对话控件: %s", needle)
		}
	}
}

// TestChatSSEParse 流式帧解析：跨块半帧拼接、多帧一次到达、[DONE]、畸形 JSON 忽略。
func TestChatSSEParse(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	path, err := filepath.Abs("app.js")
	if err != nil {
		t.Fatal(err)
	}
	script := `const fs=require('fs'),vm=require('vm');
const src=fs.readFileSync(process.argv[1],'utf8');
const a=src.indexOf('function chatParseSSE(');
const b=src.indexOf('// 发送当前输入',a);
if(a<0||b<0) throw new Error('slice not found');
const ctx={};vm.createContext(ctx);
vm.runInContext("'use strict';\n"+src.slice(a,b)+"\nthis.parse=chatParseSSE;",ctx);
const evs=[];
let buf='';
buf=ctx.parse(buf,'data: {"choices":[{"delta":{"content":"你"}}]}\n\ndata: {"cho',o=>evs.push(o));
buf=ctx.parse(buf,'ices":[{"delta":{"content":"好"}}]}\n\n',o=>evs.push(o));
buf=ctx.parse(buf,'data: [DONE]\n\n',o=>evs.push(o));
buf=ctx.parse(buf,'data: {bad json}\n\n',o=>evs.push(o));
process.stdout.write(JSON.stringify({evs:evs,buf:buf}));`
	out, err := exec.Command(node, "-e", script, path).CombinedOutput()
	if err != nil {
		t.Fatalf("SSE slice: %v\n%s", err, out)
	}
	var got struct {
		Events []map[string]any `json:"evs"`
		Buf    string           `json:"buf"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("parse result: %v\n%s", err, out)
	}
	if len(got.Events) != 3 {
		t.Fatalf("期望 3 个事件（两帧 + DONE），实际 %d: %s", len(got.Events), out)
	}
	a := got.Events[0]["obj"].(map[string]any)
	b := got.Events[1]["obj"].(map[string]any)
	if delta := a["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any); delta["content"] != "你" {
		t.Errorf("首帧正文错: %v", delta)
	}
	if delta := b["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any); delta["content"] != "好" {
		t.Errorf("跨块正文错: %v", delta)
	}
	if done, _ := got.Events[2]["done"].(bool); !done {
		t.Errorf("DONE 帧未标记完成: %v", got.Events[2])
	}
	if got.Buf != "" {
		t.Errorf("残留 buffer 应为空: %q", got.Buf)
	}
}

// TestChatBuildContent 多模态构造：纯文本回字符串；图片走 image_url part；文本文件拼正文。
func TestChatBuildContent(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	path, err := filepath.Abs("app.js")
	if err != nil {
		t.Fatal(err)
	}
	script := `const fs=require('fs'),vm=require('vm');
const src=fs.readFileSync(process.argv[1],'utf8');
const a=src.indexOf('// 构造一条消息的可发送 content');
const b=src.indexOf('// 追加一条消息气泡',a);
if(a<0||b<0) throw new Error('slice not found');
const ctx={};vm.createContext(ctx);
vm.runInContext("'use strict';\nlet chatFiles=[];\n"+src.slice(a,b)+"\nthis.build=chatBuildContent;this.setFiles=f=>{chatFiles=f};",ctx);
const r={};
ctx.setFiles([]);r.plain=ctx.build('hello');
ctx.setFiles([{name:'a.png',kind:'image',url:'data:image/png;base64,AA'}]);r.img=ctx.build('看这张');
ctx.setFiles([{name:'n.txt',kind:'text',text:'内容甲'},{name:'a.png',kind:'image',url:'data:image/png;base64,BB'}]);r.mix=ctx.build('hi');
process.stdout.write(JSON.stringify(r));`
	out, err := exec.Command(node, "-e", script, path).CombinedOutput()
	if err != nil {
		t.Fatalf("content slice: %v\n%s", err, out)
	}
	var got struct {
		Plain string           `json:"plain"`
		Img   []map[string]any `json:"img"`
		Mix   []map[string]any `json:"mix"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("parse: %v\n%s", err, out)
	}
	if got.Plain != "hello" {
		t.Errorf("纯文本应原样返回: %q", got.Plain)
	}
	if len(got.Img) != 2 || got.Img[0]["type"] != "text" || got.Img[1]["type"] != "image_url" {
		t.Errorf("图片应构造 text + image_url 两个 part: %s", out)
	}
	if len(got.Mix) != 2 {
		t.Fatalf("混合应 text + image_url: %s", out)
	}
	text := got.Mix[0]["text"].(string)
	if !strings.Contains(text, "内容甲") || !strings.Contains(text, "n.txt") {
		t.Errorf("文本文件正文未拼入: %q", text)
	}
}

// TestChatUploadReaderWiring 上传读取器：FileReader 回调必须调用 Promise 构造参数
// resolve/reject，而不是不存在的全局同名函数；且文件类型白名单不得放行任意二进制。
func TestChatUploadReaderWiring(t *testing.T) {
	src, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(src)
	// 历史 bug：(res, rej) 作为参数名，却在 onload/onerror 里调用 resolve/reject，
	// 浏览器无全局 resolve → 上传任何文件都抛 ReferenceError。静态守卫因白名单放行而漏判。
	if strings.Contains(js, "new Promise((res, rej)") {
		t.Error("上传 Promise 参数名不得为 res/rej（须与 resolve/reject 回调一致）")
	}
	for _, needle := range []string{
		"new Promise((resolve, reject)",
		"fr.onload = () => resolve(",
		"fr.onerror = () => reject(",
		"const textMIME = /^(text\\/|application\\/(json|javascript|xml|yaml|x-yaml|toml|csv))/i.test(f.type || '')",
		"const textExt = /\\.(txt|md|json|jsonl|csv|log|ya?ml|xml|html?|css|js|ts|tsx|jsx|go|py|sh|bash|sql|ini|conf|toml)$/i.test(f.name || '')",
	} {
		if !strings.Contains(js, needle) {
			t.Errorf("上传读取片段缺失: %s", needle)
		}
	}
}

// TestChatHandleFilesBehavior 真实执行 chatHandleFiles：图片走 data URL、文本读正文、
// 二进制（application/pdf + .pdf）被跳过且不动 chatFiles，超限跳过。
func TestChatHandleFilesBehavior(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	path, err := filepath.Abs("app.js")
	if err != nil {
		t.Fatal(err)
	}
	script := `const fs=require('fs'),vm=require('vm');
const src=fs.readFileSync(process.argv[1],'utf8');
const a=src.indexOf('// 文件选择/拖拽');
const b=src.indexOf('// 渲染附件列表',a);
if(a<0||b<0) throw new Error('slice not found');
const ctx={
  CHAT_FILE_MAX:5*1024*1024, CHAT_FILE_COUNT:10, CHAT_FILE_TOTAL:20*1024*1024,
  chatFiles:[],
  toast:m=>{(ctx.__toasts||(ctx.__toasts=[])).push(m)},
  ChatFileReader:function(){ return {
    readAsDataURL(){ this.result='data:image/png;base64,AA'; this.onload&&this.onload(); },
    readAsText(){ this.result='文本内容'; this.onload&&this.onload(); }
  }},
  chatRenderFiles(){},
  Array, String, Math, Error, Promise, RegExp
};vm.createContext(ctx);
vm.runInContext("'use strict';\n"+src.slice(a,b)+"\nthis.handle=chatHandleFiles;this.files=()=>ctx.chatFiles?ctx.chatFiles:chatFiles;",ctx);
(async()=>{
  await ctx.handle([{name:'a.png',type:'image/png',size:100}]);
  await ctx.handle([{name:'b.txt',type:'text/plain',size:100}]);
  await ctx.handle([{name:'c.pdf',type:'application/pdf',size:100}]);
  await ctx.handle([{name:'big.png',type:'image/png',size:9*1024*1024}]);
  const files=vm.runInContext('chatFiles',ctx);
  process.stdout.write(JSON.stringify({files:files,toasts:ctx.__toasts||[]}));
})().catch(e=>{console.error(e);process.exit(1)});`
	out, err := exec.Command(node, "-e", script, path).CombinedOutput()
	if err != nil {
		t.Fatalf("handle files slice: %v\n%s", err, out)
	}
	var got struct {
		Files  []map[string]any `json:"files"`
		Toasts []string         `json:"toasts"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("parse: %v\n%s", err, out)
	}
	if len(got.Files) != 2 || got.Files[0]["kind"] != "image" || got.Files[1]["kind"] != "text" {
		t.Fatalf("应保留 1 图 + 1 文本: %s", out)
	}
	if len(got.Toasts) != 2 {
		t.Errorf("pdf 与超限各应有一条跳过提示: %s", out)
	}
}

// TestChatThinkingParamMatrix 思考参数：跟随默认不发；具体档位→reasoning_effort；
// off 需模型支持→thinking.disabled，不支持则拒绝。
func TestChatThinkingParamMatrix(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	path, err := filepath.Abs("app.js")
	if err != nil {
		t.Fatal(err)
	}
	script := `const fs=require('fs'),vm=require('vm');
const src=fs.readFileSync(process.argv[1],'utf8');
const a=src.indexOf('// 把请求体需要的思考参数写入 body');
const b=src.indexOf('// 文件选择/拖拽',a);
if(a<0||b<0) throw new Error('slice not found');
const ctx={
  $:id=>id==='chatEffort'?{value:ctx.__eff}:null,
  chatCurModel:()=>ctx.__model
};vm.createContext(ctx);
vm.runInContext("'use strict';\n"+src.slice(a,b)+"\nthis.apply=chatApplyThinking;",ctx);
const r={};
ctx.__eff='__default__';ctx.__model={id:'m'};let body={};r.def={ok:ctx.apply(body),body};
ctx.__eff='high';ctx.__model={id:'m',reasoning_supported_efforts:['low','high']};body={};r.high={ok:ctx.apply(body),body};
ctx.__eff='__off__';ctx.__model={id:'m',can_disable_thinking:true,reasoning_supported_efforts:['low','off']};body={};r.off={ok:ctx.apply(body),body};
ctx.__eff='__off__';ctx.__model={id:'m',reasoning_supported_efforts:['low']};body={};r.offBad={ok:ctx.apply(body),body};
process.stdout.write(JSON.stringify(r));`
	out, err := exec.Command(node, "-e", script, path).CombinedOutput()
	if err != nil {
		t.Fatalf("thinking slice: %v\n%s", err, out)
	}
	var got map[string]struct {
		OK   bool           `json:"ok"`
		Body map[string]any `json:"body"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("parse: %v\n%s", err, out)
	}
	if !got["def"].OK || len(got["def"].Body) != 0 {
		t.Errorf("跟随默认应不注入参数: %s", out)
	}
	if got["high"].Body["reasoning_effort"] != "high" {
		t.Errorf("档位应写 reasoning_effort: %s", out)
	}
	th, _ := got["off"].Body["thinking"].(map[string]any)
	if !got["off"].OK || th["type"] != "disabled" {
		t.Errorf("off 应注入 thinking.disabled: %s", out)
	}
	if _, has := got["off"].Body["reasoning_effort"]; has {
		t.Errorf("off 不得同时带 reasoning_effort: %s", out)
	}
	if got["offBad"].OK || len(got["offBad"].Body) != 0 {
		t.Errorf("模型不支持关思考时应拒绝且不动 body: %s", out)
	}
}

// TestChatFreeModelDefault 默认模型选择：免费模型（promo_factor=0 / credits=x0.00 /
// 限时免费标签）优先，其次 is_default，再取首个。
func TestChatFreeModelDefault(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	path, err := filepath.Abs("app.js")
	if err != nil {
		t.Fatal(err)
	}
	script := `const fs=require('fs'),vm=require('vm');
const src=fs.readFileSync(process.argv[1],'utf8');
const a=src.indexOf('// 免费模型判定');
const b=src.indexOf('// 常用专家下拉',a);
if(a<0||b<0) throw new Error('slice not found');
const ctx={};vm.createContext(ctx);
vm.runInContext("'use strict';\n"+src.slice(a,b)+"\nthis.free=chatIsFree;",ctx);
process.stdout.write(JSON.stringify({
  promo0:ctx.free({promo_factor:0}),
  credit0:ctx.free({credits:'x0.00'}),
  label:ctx.free({promo_label:'限时免费'}),
  paid:ctx.free({credits:'x0.08',promo_label:null}),
  plain:ctx.free(null)
}));`
	out, err := exec.Command(node, "-e", script, path).CombinedOutput()
	if err != nil {
		t.Fatalf("free slice: %v\n%s", err, out)
	}
	var got map[string]bool
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("parse: %v\n%s", err, out)
	}
	for _, k := range []string{"promo0", "credit0", "label"} {
		if !got[k] {
			t.Errorf("%s 应判为免费: %s", k, out)
		}
	}
	for _, k := range []string{"paid", "plain"} {
		if got[k] {
			t.Errorf("%s 不应判为免费: %s", k, out)
		}
	}
}

// TestChatContextOptions 上下文档位：300K 默认、600K/960K/1M 跟随模型声明、
// 无声明时给跟随项。
func TestChatContextOptions(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	path, err := filepath.Abs("app.js")
	if err != nil {
		t.Fatal(err)
	}
	script := `const fs=require('fs'),vm=require('vm');
const src=fs.readFileSync(process.argv[1],'utf8');
const a=src.indexOf('// 上下文档位：来自模型');
const b=src.indexOf('// 常用专家下拉',a);
if(a<0||b<0) throw new Error('slice not found');
const ctx={
  $:id=>id==='chatCtx'?ctx.__sel:null,
  chatCurModel:()=>ctx.__model
};vm.createContext(ctx);
vm.runInContext("'use strict';\n"+src.slice(a,b)+"\nthis.apply=chatApplyContexts;",ctx);
const r={};
ctx.__sel={innerHTML:'',value:''};ctx.__model={context_window:{supported:[300000,600000,960000],default:300000}};ctx.apply();r.hy={html:ctx.__sel.innerHTML,value:ctx.__sel.value};
ctx.__sel={innerHTML:'',value:''};ctx.__model={context_window:{supported:[300000,600000,1000000]}};ctx.apply();r.ds={html:ctx.__sel.innerHTML,value:ctx.__sel.value};
ctx.__sel={innerHTML:'',value:''};ctx.__model={};ctx.apply();r.none={html:ctx.__sel.innerHTML,value:ctx.__sel.value};
process.stdout.write(JSON.stringify(r));`
	out, err := exec.Command(node, "-e", script, path).CombinedOutput()
	if err != nil {
		t.Fatalf("context slice: %v\n%s", err, out)
	}
	var got map[string]struct {
		HTML  string `json:"html"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("parse: %v\n%s", err, out)
	}
	if got["hy"].Value != "300000" || !strings.Contains(got["hy"].HTML, "960K") {
		t.Errorf("hy 档位应含 960K 且默认 300000: %s", out)
	}
	if !strings.Contains(got["ds"].HTML, "1M") {
		t.Errorf("deepseek 档位应含 1M: %s", out)
	}
	if got["none"].HTML == "" || !strings.Contains(got["none"].HTML, "跟随模型默认") {
		t.Errorf("无声明时应给跟随项: %s", out)
	}
}

// TestChatExpertSystemInjection 专家注入：选中专家时 system=专家提示+自定义叠加；
// 通用助手（空 prompt）只发自定义 system；未选专家且有自定义则仅自定义。
func TestChatExpertSystemInjection(t *testing.T) {
	src, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(src)
	for _, needle := range []string{
		"const CHAT_EXPERTS = [",
		"{ id: 'dev', name: '开发全能'",
		"{ id: 'qa', name: '测试架构'",
		"const expert = CHAT_EXPERTS.find(e => e.id === expId);",
		"if (expert && expert.prompt) sysParts.push(expert.prompt);",
		"if (sys) sysParts.push(sys);",
		"body.messages.push({ role: 'system', content: sysParts.join('\\n\\n') })",
	} {
		if !strings.Contains(js, needle) {
			t.Errorf("专家注入片段缺失: %s", needle)
		}
	}
}

// TestChatExpertDropdownPopulates 回归：HTML 预置了 1 个占位 option，旧守卫
// `if (sel.options.length) return` 会误判「已初始化」，导致六个专家永远填不进去。
func TestChatExpertDropdownPopulates(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	path, err := filepath.Abs("app.js")
	if err != nil {
		t.Fatal(err)
	}
	script := `const fs=require('fs'),vm=require('vm');
const src=fs.readFileSync(process.argv[1],'utf8');
const a=src.indexOf('function chatApplyExperts()');
const b=src.indexOf('\n}\n',a)+3;
if(a<0||b<3) throw new Error('slice not found');
const experts=[{id:'',name:'通用助手',prompt:''},{id:'dev',name:'开发全能',prompt:'x'},{id:'review',name:'代码评审',prompt:'x'},{id:'doc',name:'文档写作',prompt:'x'},{id:'data',name:'数据分析',prompt:'x'},{id:'qa',name:'测试架构',prompt:'x'}];
const ctx={ $:id=>id==='chatExpert'?ctx.__sel:null, CHAT_EXPERTS:experts, esc:s=>String(s==null?'':s) };vm.createContext(ctx);
vm.runInContext("'use strict';\n"+src.slice(a,b)+"\nthis.apply=chatApplyExperts;",ctx);
ctx.__sel={options:[{value:''}],innerHTML:'',value:'',dataset:{}};
ctx.apply();const first=ctx.__sel.innerHTML;const ready1=ctx.__sel.dataset.chatExpertsReady;
ctx.__sel.innerHTML='PRESET';ctx.apply();const second=ctx.__sel.innerHTML;
process.stdout.write(JSON.stringify({first:first,ready:ready1,second:second}));`
	out, err := exec.Command(node, "-e", script, path).CombinedOutput()
	if err != nil {
		t.Fatalf("expert slice: %v\n%s", err, out)
	}
	var got struct {
		First  string `json:"first"`
		Ready  string `json:"ready"`
		Second string `json:"second"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("parse: %v\n%s", err, out)
	}
	if n := strings.Count(got.First, "<option"); n != 6 {
		t.Fatalf("首次填充应有 6 个专家，实际 %d: %s", n, out)
	}
	if got.Ready != "1" {
		t.Errorf("应写入初始化标记: %s", out)
	}
	if got.Second != "PRESET" {
		t.Errorf("重复调用不应重建下拉: %s", out)
	}
}

// TestChatWebSearchToggle 联网开关：HTML 默认选中「开启」，发送时按值注入私有字段；
// 关闭时不注入，网关零开销。
func TestChatWebSearchToggle(t *testing.T) {
	htmlSrc, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	h := string(htmlSrc)
	// 默认选中必须落在 value="1"（开启），不能是关闭。
	onSelected := strings.Contains(h, `<option value="1" selected>开启（默认）</option>`)
	if !onSelected {
		t.Error("联网搜索下拉默认应选中「开启」")
	}
	if !strings.Contains(h, `<option value="0">关闭</option>`) {
		t.Error("联网搜索下拉缺「关闭」选项")
	}

	jsSrc, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(jsSrc)
	for _, needle := range []string{
		"const webSel = $('chatWeb');",
		"if (webSel && webSel.value === '1') body.web_search = true;",
	} {
		if !strings.Contains(js, needle) {
			t.Errorf("联网发送逻辑缺失: %s", needle)
		}
	}
}

// TestChatSessionPersistenceHelpers 会话落盘：多模态图片转 [图片] 占位，标题取首条用户消息。
func TestChatSessionPersistenceHelpers(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	path, err := filepath.Abs("app.js")
	if err != nil {
		t.Fatal(err)
	}
	script := `const fs=require('fs'),vm=require('vm');
const src=fs.readFileSync(process.argv[1],'utf8');
const a=src.indexOf('// 把多模态 content 压成可落盘文本');
const b=src.indexOf('// 新建会话：当前会话先落盘',a);
if(a<0||b<0) throw new Error('slice not found');
const ctx={};vm.createContext(ctx);
vm.runInContext("'use strict';\n"+src.slice(a,b)+"\nthis.store=chatContentForStore;this.title=chatTitle;",ctx);
process.stdout.write(JSON.stringify({
  plain:ctx.store('你好'),
  img:ctx.store([{type:'text',text:'看图'},{type:'image_url',image_url:{url:'data:image/png;base64,AAA'}}]),
  title:ctx.title([{role:'assistant',content:'hi'},{role:'user',content:'  今天天气怎么样  '}]),
  empty:ctx.title([])
}));`
	out, err := exec.Command(node, "-e", script, path).CombinedOutput()
	if err != nil {
		t.Fatalf("persistence slice: %v\n%s", err, out)
	}
	var got map[string]string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("parse: %v\n%s", err, out)
	}
	if got["plain"] != "你好" {
		t.Errorf("纯文本应原样: %s", out)
	}
	if !strings.Contains(got["img"], "看图") || !strings.Contains(got["img"], "[图片]") || strings.Contains(got["img"], "base64") {
		t.Errorf("图片应转占位、base64 不得落盘: %s", out)
	}
	if got["title"] != "今天天气怎么样" {
		t.Errorf("标题应取首条用户消息并去空格: %q", got["title"])
	}
	if got["empty"] != "未命名会话" {
		t.Errorf("空会话标题: %q", got["empty"])
	}
}

// TestChatEditAndRegenRollback 编辑/重新生成：编辑 user 回退到此条之前；
// 重新生成 assistant 回退到对应 user（含），丢弃该回复及其后。
func TestChatEditAndRegenRollback(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	path, err := filepath.Abs("app.js")
	if err != nil {
		t.Fatal(err)
	}
	script := `const fs=require('fs'),vm=require('vm');
const src=fs.readFileSync(process.argv[1],'utf8');
const a=src.indexOf('/* 消息操作：编辑用户消息');
const b=src.indexOf('/* 事件绑定：守卫式',a);
if(a<0||b<0) throw new Error('slice not found');
const ctx={
  chatSending:false,
  chatMsgs:[],
  __input:{value:'',focus(){}},
  $:id=>id==='chatInput'?ctx.__input:null,
  chatContentForStore:s=>typeof s==='string'?s:'',
  chatRender(){}, chatPersist(){}, toast(){}
};vm.createContext(ctx);
vm.runInContext("'use strict';\n"+src.slice(a,b)+"\nthis.edit=chatEditAt;this.regen=chatRegenAt;",ctx);
// 编辑第 1 条 user（index 0）：回退到空，输入框填入原文
ctx.chatMsgs=[{role:'user',content:'原文'},{role:'assistant',content:'旧答'},{role:'user',content:'追问'}];
ctx.edit(0);const afterEdit=JSON.stringify(ctx.chatMsgs);const filled=ctx.__input.value;
// 重新生成第 1 条 assistant（index 1）：回退到对应 user（含）
ctx.chatMsgs=[{role:'user',content:'问'},{role:'assistant',content:'旧答'},{role:'user',content:'追问'},{role:'assistant',content:'答2'}];
ctx.regen(1);const afterRegen=JSON.stringify(ctx.chatMsgs);
process.stdout.write(JSON.stringify({afterEdit:afterEdit,filled:filled,afterRegen:afterRegen}));`
	out, err := exec.Command(node, "-e", script, path).CombinedOutput()
	if err != nil {
		t.Fatalf("edit/regen slice: %v\n%s", err, out)
	}
	var got struct {
		AfterEdit  string `json:"afterEdit"`
		Filled     string `json:"filled"`
		AfterRegen string `json:"afterRegen"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("parse: %v\n%s", err, out)
	}
	if got.AfterEdit != "[]" || got.Filled != "原文" {
		t.Errorf("编辑应回退到空并填原文: %s", out)
	}
	if got.AfterRegen != `[{"role":"user","content":"问"}]` {
		t.Errorf("重新生成应回退到对应 user（含）: %s", out)
	}
}

// TestChatCapabilitySystem 能力目录注入：从 /v1/models 标记提取视频/生图模型 ID，
// 不编造元数据；空视频列表给「取不到目录」而非「不支持」；与当前模型能力叠加。
func TestChatCapabilitySystem(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	path, err := filepath.Abs("app.js")
	if err != nil {
		t.Fatal(err)
	}
	script := `const fs=require('fs'),vm=require('vm');
const src=fs.readFileSync(process.argv[1],'utf8');
const a=src.indexOf('function chatCapabilitySystem(');
const b=src.indexOf('/* ── 会话管理',a);
if(a<0||b<0) throw new Error('slice not found');
const ctx={};vm.createContext(ctx);
vm.runInContext("'use strict';\n"+src.slice(a,b)+"\nthis.cap=chatCapabilitySystem;",ctx);
const models=[
  {id:'cn:minimax-h3',video_generation:true},
  {id:'cn:kling-v4',video_generation:true},
  {id:'cn:hy-image',image_generation:true},
  {id:'cn:chat',supports_images:true,supports_tool_call:true,supports_reasoning:true}
];
process.stdout.write(JSON.stringify({
  full:ctx.cap(models,models[3]),
  noVideo:ctx.cap([{id:'cn:chat'}],null),
  empty:ctx.cap([],null)
}));`
	out, err := exec.Command(node, "-e", script, path).CombinedOutput()
	if err != nil {
		t.Fatalf("capability slice: %v\n%s", err, out)
	}
	var got map[string]string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("parse: %v\n%s", err, out)
	}
	full := got["full"]
	for _, want := range []string{"cn:minimax-h3", "cn:kling-v4", "cn:hy-image", "/v1/videos/generations", "当前所选模型 cn:chat"} {
		if !strings.Contains(full, want) {
			t.Errorf("能力目录缺 %q: %s", want, full)
		}
	}
	if strings.Contains(full, "1080P") || strings.Contains(full, "45s") {
		t.Errorf("不应编造分辨率/时长: %s", full)
	}
	if nv := got["noVideo"]; !strings.Contains(nv, "暂时取不到视频模型目录") || !strings.Contains(nv, "不要断言网关不支持视频") {
		t.Errorf("空视频应引导模型说取不到目录、且明确禁止断言不支持: %s", nv)
	}
	if em := got["empty"]; !strings.Contains(em, "未声明") {
		t.Errorf("空列表: %s", em)
	}
}

// TestChatCapabilitySystemWired 能力目录必须接入 chatSend 的 system 构造。
func TestChatCapabilitySystemWired(t *testing.T) {
	js, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	s := string(js)
	for _, needle := range []string{
		"const capText = chatCapabilitySystem(chatModels, chatCurModel());",
		"if (capText) sysParts.push(capText);",
	} {
		if !strings.Contains(s, needle) {
			t.Errorf("能力目录未接入发送: %s", needle)
		}
	}
}
