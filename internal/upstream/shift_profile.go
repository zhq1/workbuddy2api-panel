// shift_profile.go 维护「当前生效的 Shift 客户端对齐档案」。
//
// 为什么不是常量：Shift 升级后 UA 里的 Chrome 版本、应用版本、rustls 版本都可能变，
// 写死的常量会让网关重新变成「另一个客户端」，上游风控又会开始踢借用号。
// 本文件保存运行期档案（可由本地安装包 + 源码仓库自动同步更新），所有出站对齐
// 路径都从 CurrentShiftProfile() 读取，而不是直接引用写死的常量。
//
// 默认值仍是 0.10.8 取证基线（ShiftUA / ShiftJA4），同步失败或关闭自动同步时行为
// 与引入自动同步前逐字节一致。
package upstream

import (
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// ShiftTLSProfileRustls023 已验证的 Shift TLS 档位：rustls 0.23.x + ring。
	// 实测 JA4 t13d0b0aht_61a7ad8aa9b6_867a6ff6dde3（Shift 0.10.8 / rustls 0.23.43）。
	ShiftTLSProfileRustls023 = "rustls-0.23"
	// ShiftTLSProfileUnknown 档案显示上游 rustls 大版本已变化、本端尚未重新取证。
	ShiftTLSProfileUnknown = "unknown"
)

// ShiftClientProfile 是对齐时使用的 Shift 客户端档案。
//
// 只存公开指纹信息（UA / 版本 / TLS 栈版本），不含任何令牌或账号数据。
type ShiftClientProfile struct {
	// Version 源码仓库记录的 Shift 应用版本（如 0.10.8）。
	Version string `json:"version,omitempty"`
	// LocalVersion 本地安装包探测到的版本（macOS Info.plist；其它平台可能为空）。
	LocalVersion string `json:"local_version,omitempty"`
	// UA 对齐号出站全路径使用的 User-Agent。
	UA string `json:"ua"`
	// RustlsVersion Shift 源码 Cargo.lock 里的 rustls 版本。
	RustlsVersion string `json:"rustls_version,omitempty"`
	// RingVersion Shift 源码 Cargo.lock 里的 ring 版本（rustls 密码学后端）。
	RingVersion string `json:"ring_version,omitempty"`
	// TLSProfile 当前采用的 TLS ClientHello 档位标识。
	TLSProfile string `json:"tls_profile,omitempty"`
	// TLSVerified TLS ClientHello 是否与已取证档位（rustls 0.23）一致。
	TLSVerified bool `json:"tls_verified"`
	// Source 档案来源：builtin / local / github / local+github。
	Source string `json:"source"`
	// BinaryPath 本地探测到的 Shift 可执行文件路径（仅用于诊断）。
	BinaryPath string `json:"binary_path,omitempty"`
	// SyncedAt 最近一次同步时间；builtin 档位为零值。
	SyncedAt time.Time `json:"synced_at,omitempty"`
	// Warnings 同步过程中的降级/不一致提示（面板与启动日志透出）。
	Warnings []string `json:"warnings,omitempty"`
}

// shiftUARe 合法的浏览器 UA 形态（Shift 的 DEFAULT_HTTP_USER_AGENT 是浏览器串；
// WorkBuddy/5.13.1 CLI/... 这类桌面端 UA 不在对齐范围内）。
// Chrome desktop UA token shape as emitted by Shift: AppleWebKit/x.y, Chrome/a.b.c.d, Safari/x.yy.
// Exact component counts stop the match before adjacent digits in binary blobs.
const shiftBrowserUABody = `Mozilla/5\.0 \([^)]{1,120}\) AppleWebKit/[0-9]+\.[0-9]+ \(KHTML, like Gecko\) Chrome/[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+ Safari/[0-9]+\.[0-9]{2}`

var shiftUARe = regexp.MustCompile(`^` + shiftBrowserUABody + `$`)

// ValidShiftUA 判断 UA 是否为可接受的 Shift 浏览器 UA。
func ValidShiftUA(ua string) bool {
	ua = strings.TrimSpace(ua)
	return ua != "" && len(ua) <= 256 && shiftUARe.MatchString(ua)
}

// DefaultShiftProfile 返回内置基线档案（Shift 0.10.8 真机取证）。
func DefaultShiftProfile() ShiftClientProfile {
	return ShiftClientProfile{
		Version:       "0.10.8",
		UA:            ShiftUA,
		RustlsVersion: "0.23.43",
		RingVersion:   "0.17.14",
		TLSProfile:    ShiftTLSProfileRustls023,
		TLSVerified:   true,
		Source:        "builtin",
	}
}

var (
	shiftProfileMu sync.RWMutex
	shiftProfile   = DefaultShiftProfile()
)

// CurrentShiftProfile 返回当前生效的对齐档案（副本，调用方修改不影响全局）。
func CurrentShiftProfile() ShiftClientProfile {
	shiftProfileMu.RLock()
	p := shiftProfile
	p.Warnings = append([]string(nil), p.Warnings...)
	shiftProfileMu.RUnlock()
	return p
}

// SetShiftProfile 规范化并替换全局对齐档案；返回实际生效的档案。
// UA 非法时回落到内置 ShiftUA，避免同步到脏数据把出站 UA 写坏。
func SetShiftProfile(p ShiftClientProfile) ShiftClientProfile {
	p.UA = strings.TrimSpace(p.UA)
	if !ValidShiftUA(p.UA) {
		p.UA = ShiftUA
	}
	if p.TLSProfile == "" {
		p.TLSProfile = ShiftTLSProfileRustls023
	}
	if p.Source == "" {
		p.Source = "builtin"
	}
	p.Warnings = append([]string(nil), p.Warnings...)
	shiftProfileMu.Lock()
	shiftProfile = p
	shiftProfileMu.Unlock()
	return CurrentShiftProfile()
}

// ResetShiftProfile 恢复内置基线（测试隔离用）。
func ResetShiftProfile() {
	SetShiftProfile(DefaultShiftProfile())
}

// CurrentShiftUA 返回当前对齐档案的 UA。仅对齐借用路径调用；未对齐路径保持原 UA。
func CurrentShiftUA() string {
	shiftProfileMu.RLock()
	ua := shiftProfile.UA
	shiftProfileMu.RUnlock()
	if ua == "" {
		return ShiftUA
	}
	return ua
}

// CurrentShiftTLSProfile 返回当前 TLS 档位标识（未知时仍沿用已验证档位，由
// TLSVerified=false + Warnings 提示需要重新取证）。
func CurrentShiftTLSProfile() string {
	shiftProfileMu.RLock()
	tp := shiftProfile.TLSProfile
	shiftProfileMu.RUnlock()
	if tp == "" {
		return ShiftTLSProfileRustls023
	}
	return tp
}
