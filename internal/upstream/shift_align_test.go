// shift_align_test.go 钉住「Shift 借用指纹对齐」的边界：
// 只有 main 打开 ShiftBorrowAlign（= 借用总开关 && align_client_identity）且
// 该账号此刻确实在用借来的 Shift AT 时才改变出站指纹；关闭借用/关闭对齐/未借用/
// 自有凭据号一律与旧行为逐字节一致。
package upstream

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
)

func borrowedProbeAuth() *auth.Auth {
	a := &auth.Auth{UID: "u-shift", AccessToken: "own-at", RefreshToken: "own-rt", Nickname: "shift"}
	a.SetBorrowedAccessToken("shift-at")
	return a
}

// 覆盖矩阵 SA-03-01~03：X-Client-Platform 三态（对齐+借用→macos；对齐关闭或未借用→windows）。
// 编号 SA-03-01 | 场景 对齐开启且已借用 | 输入 ShiftBorrowAlign=true + borrowed AT |
// 预期 Common/Chat/Billing 三族 X-Client-Platform=macos | 实际 逐头断言 | 覆盖目标 对齐主路径
// 编号 SA-03-02 | 场景 对齐关闭且已借用 | 输入 ShiftBorrowAlign=false + borrowed AT |
// 预期 三族 X-Client-Platform=windows（零回归） | 实际 逐头断言 | 覆盖目标 开关关闭
// 编号 SA-03-03 | 场景 对齐开启但未借用 | 输入 ShiftBorrowAlign=true + 自有 AT |
// 预期 三族 X-Client-Platform=windows | 实际 逐头断言 | 覆盖目标 自有凭据号不受影响
func TestShiftBorrowAlignPlatformHeader(t *testing.T) {
	for _, tc := range []struct {
		id      string
		align   bool
		borrow  bool
		wantPlt string
	}{
		{"SA-03-01", true, true, "macos"},
		{"SA-03-02", false, true, "windows"},
		{"SA-03-03", true, false, "windows"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			c := New()
			c.ShiftBorrowAlign = tc.align
			a := &auth.Auth{UID: "u-shift", AccessToken: "own-at", RefreshToken: "own-rt", Nickname: "shift"}
			if tc.borrow {
				a.SetBorrowedAccessToken("shift-at")
			}
			for _, b := range builders {
				req := httptest.NewRequest("POST", "https://www.workbuddy.cn/v2/report", nil)
				b.set(c, req, a)
				if got := req.Header.Get("X-Client-Platform"); got != tc.wantPlt {
					t.Errorf("%s %s: X-Client-Platform = %q want %q", tc.id, b.name, got, tc.wantPlt)
				}
			}
		})
	}
}

// 覆盖矩阵 SA-03-04：签到族 UA 平台段（对齐+借用→macOS；其余→Windows）。
// 编号 SA-03-04 | 场景 签到 UA | 输入 两条签到路径 × (对齐开+借用 / 对齐关+借用 / 对齐开未借用) |
// 预期 仅第一种为 Macintosh UA，其余保持 Windows NT 10.0 | 实际 BillingHeaders UA 断言 | 覆盖目标 计费族指纹暴雷
func TestShiftBorrowAlignCheckinUA(t *testing.T) {
	paths := []string{"/billing/meter/daily-checkin", "/billing/meter/checkin-activity-status"}
	for _, tc := range []struct {
		id       string
		align    bool
		borrow   bool
		wantHead string
	}{
		{"SA-03-04-macos", true, true, "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36"},
		{"SA-03-04-off", false, true, "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36"},
		{"SA-03-04-unborrowed", true, false, "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			c := New()
			c.ShiftBorrowAlign = tc.align
			a := &auth.Auth{UID: "u-shift", AccessToken: "own-at", RefreshToken: "own-rt", Nickname: "shift"}
			if tc.borrow {
				a.SetBorrowedAccessToken("shift-at")
			}
			for _, p := range paths {
				req := httptest.NewRequest("POST", "https://www.workbuddy.cn"+p, nil)
				c.BillingHeaders(req, a)
				if ua := req.Header.Get("User-Agent"); !strings.HasPrefix(ua, tc.wantHead) {
					t.Errorf("%s %s: UA = %q want prefix %q", tc.id, p, ua, tc.wantHead)
				}
				if tc.borrow && tc.align {
					if !strings.Contains(req.Header.Get("Authorization"), "shift-at") {
						t.Errorf("%s: Authorization 未使用借用 AT: %q", tc.id, req.Header.Get("Authorization"))
					}
				}
			}
		})
	}
}

// 覆盖矩阵 SA-03-05：X-Device-Token 来源优先级在对齐模式下的收窄。
// 编号 SA-03-05 | 场景 设备 token 注入 | 输入 四种组合（对齐+借用+仅全局 / 对齐关+借用+仅全局 /
// 对齐+未借用+仅全局 / 对齐+借用+账号级+全局） |
// 预期 仅第一组不注入，其余依次注入全局、全局、账号级 | 实际 Chat/Billing 头断言 | 覆盖目标 拒绝多设备特征
func TestShiftBorrowAlignDeviceToken(t *testing.T) {
	for _, tc := range []struct {
		id      string
		align   bool
		borrow  bool
		acctTok string
		want    string
	}{
		{"SA-03-05-masked", true, true, "", ""},
		{"SA-03-05-off", false, true, "", "global-tok"},
		{"SA-03-05-unborrowed", true, false, "", "global-tok"},
		{"SA-03-05-acct-wins", true, true, "acct-tok", "acct-tok"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			c := New()
			c.ShiftBorrowAlign = tc.align
			c.DeviceToken = "global-tok"
			a := &auth.Auth{UID: "u-shift", AccessToken: "own-at", RefreshToken: "own-rt", DeviceToken: tc.acctTok}
			if tc.borrow {
				a.SetBorrowedAccessToken("shift-at")
			}
			for _, tc2 := range []struct {
				name string
				set  func(*http.Request)
			}{
				{"chat", func(r *http.Request) { c.ChatHeaders(r, a, "", ChatMeta{}) }},
				{"billing", func(r *http.Request) { c.BillingHeaders(r, a) }},
			} {
				req := httptest.NewRequest("POST", "https://www.workbuddy.cn/v2/report", nil)
				tc2.set(req)
				if got := req.Header.Get("X-Device-Token"); got != tc.want {
					t.Errorf("%s %s: X-Device-Token = %q want %q", tc.id, tc2.name, got, tc.want)
				}
			}
		})
	}
}

// 覆盖矩阵 SA-03-06/07：Shift 借用对齐号 UA 逐字节等于 Shift 桌面端串；关闭/未借用零回归。
// 编号 SA-03-06 | 场景 对齐+借用全路径 UA | 输入 chat/billing/checkin/RPC/desktop/UserAgent覆盖 |
// 预期 User-Agent 恒等于 ShiftUA（Chrome/152.0.0.0 Safari/537.36，无 Electron 段） | 实际 逐路径头断言 | 覆盖目标 逐字节对齐 Shift
// 编号 SA-03-07 | 场景 对齐关闭或未借用 | 输入 同上路径 × 两种状态 |
// 预期 保持 WorkBuddy 三段式 / axios/1.16.1 / Chrome/138 Electron / 自定义 UA | 实际 逐路径头断言 | 覆盖目标 开关边界零泄漏
func TestShiftBorrowAlignUAExact(t *testing.T) {
	const (
		chatUA    = "WorkBuddy/5.13.1 WorkBuddy/5.13.1 CLI/2.185.0"
		axiosUA   = "axios/1.16.1"
		checkinRe = "Chrome/138.0.7204.251 Electron/37.10.3 Safari/537.36"
	)
	for _, tc := range []struct {
		id      string
		align   bool
		borrow  bool
		cfgUA   string
		aligned bool
	}{
		{"SA-03-06", true, true, "", true},
		{"SA-03-06-config-ua", true, true, "custom-ua", true},
		{"SA-03-07-off", false, true, "", false},
		{"SA-03-07-unborrowed", true, false, "", false},
	} {
		t.Run(tc.id, func(t *testing.T) {
			c := New()
			c.ShiftBorrowAlign = tc.align
			c.UserAgent = tc.cfgUA
			a := &auth.Auth{UID: "u-shift", AccessToken: "own-at", RefreshToken: "own-rt", Nickname: "shift"}
			if tc.borrow {
				a.SetBorrowedAccessToken("shift-at")
			}
			type probe struct {
				name string
				ua   func() string
			}
			probes := []probe{
				{"chat", func() string {
					req := httptest.NewRequest("POST", "https://www.workbuddy.cn/v2/chat/completions", nil)
					c.ChatHeaders(req, a, "", ChatMeta{})
					return req.Header.Get("User-Agent")
				}},
				{"billing", func() string {
					req := httptest.NewRequest("POST", "https://www.workbuddy.cn/billing/meter/get-user-resource-summary", nil)
					c.BillingHeaders(req, a)
					return req.Header.Get("User-Agent")
				}},
				{"checkin", func() string {
					req := httptest.NewRequest("POST", "https://www.workbuddy.cn/billing/meter/daily-checkin", nil)
					c.BillingHeaders(req, a)
					return req.Header.Get("User-Agent")
				}},
				{"rpc", func() string {
					req := httptest.NewRequest("POST", "https://www.workbuddy.cn/v2/report", nil)
					c.CommonHeaders(req, a)
					return req.Header.Get("User-Agent")
				}},
				{"desktop", func() string { return c.desktopUA(a) }},
				{"userAgent", func() string { return c.userAgent(a) }},
			}
			for _, p := range probes {
				got := p.ua()
				if tc.aligned {
					if got != ShiftUA {
						t.Errorf("%s %s: UA = %q want %q", tc.id, p.name, got, ShiftUA)
					}
					continue
				}
				// 非对齐态：不得出现 Shift 的 Chrome/152 串。
				if got == ShiftUA || strings.Contains(got, "Chrome/152.0.0.0") {
					t.Errorf("%s %s: 非对齐态泄漏 Shift UA: %q", tc.id, p.name, got)
				}
				switch {
				case tc.cfgUA != "":
					if got != tc.cfgUA {
						t.Errorf("%s %s: UA = %q want %q", tc.id, p.name, got, tc.cfgUA)
					}
				case p.name == "chat" || p.name == "rpc" || p.name == "userAgent":
					if got != chatUA {
						t.Errorf("%s %s: UA = %q want %q", tc.id, p.name, got, chatUA)
					}
				case p.name == "billing":
					if got != axiosUA {
						t.Errorf("%s %s: UA = %q want %q", tc.id, p.name, got, axiosUA)
					}
				case p.name == "checkin":
					if !strings.HasSuffix(got, checkinRe) {
						t.Errorf("%s %s: UA = %q want suffix %q", tc.id, p.name, got, checkinRe)
					}
				case p.name == "desktop":
					if got != chatUA {
						t.Errorf("%s %s: UA = %q want %q", tc.id, p.name, got, chatUA)
					}
				}
			}
		})
	}
}
