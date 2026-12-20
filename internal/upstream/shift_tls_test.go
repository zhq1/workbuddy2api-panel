// shift_tls_test.go 钉住 Shift 借用对齐号的 TLS ClientHello 指纹：
// 真机抓包（testdata/shift_client_hello.bin，258 字节，取自 Shift 0.10.8
// macOS 二进制的 /billing/* CONNECT 握手）与 uTLS 复刻逐字段比对。
// 编号 SH-TLS-01 | 场景 真机夹具指纹自证 | 输入 抓包原始 ClientHello | 预期 JA4=ShiftJA4 且字段完整 |
// 实际 parseClientHello 断言 | 覆盖目标 防止夹具/常量口径漂移
// 编号 SH-TLS-02 | 场景 uTLS 复刻与真机一致 | 输入 TLSFingerprintShift ×24 次握手 |
// 预期 JA4 恒等、cipher/扩展/group/sigalgs/ALPN/版本逐项一致、扩展顺序随机 | 实际 抓包解析断言 | 覆盖目标 主路径
// 编号 SH-TLS-03 | 场景 上下文覆盖与回退 | 输入 默认 node 拨号器 + 上下文 shift / 无上下文 |
// 预期 前者 ShiftJA4，后者 OfficialJA4 | 实际 抓包解析断言 | 覆盖目标 每请求档位切换不污染默认档
// 编号 SH-TLS-04 | 场景 档位选择矩阵 | 输入 align/borrow/tls_fp 组合 | 预期 仅对齐借用→shift |
// 实际 tlsFingerprintForAuth 断言 | 覆盖目标 关闭借用/关闭对齐零回归
package upstream

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"os"
	"slices"
	"testing"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
)

func shiftWantCiphers() []uint16 {
	return []uint16{0x1302, 0x1301, 0x1303, 0xc02c, 0xc02b, 0xcca9, 0xc030, 0xc02f, 0xcca8, 0x00ff}
}

func shiftWantExts() []uint16 {
	return []uint16{0, 5, 10, 11, 13, 16, 23, 35, 43, 45, 51}
}

func shiftWantSigAlgs() []uint16 {
	return []uint16{0x0503, 0x0403, 0x0807, 0x0806, 0x0805, 0x0804, 0x0601, 0x0501, 0x0401}
}

func assertShiftFields(t *testing.T, tag string, f *helloFields) {
	t.Helper()
	if got := f.ja4(); got != ShiftJA4 {
		t.Errorf("%s JA4 = %s want %s", tag, got, ShiftJA4)
	}
	if !slices.Equal(f.ciphers, shiftWantCiphers()) {
		t.Errorf("%s ciphers = %v want %v", tag, f.ciphers, shiftWantCiphers())
	}
	exts := slices.Clone(f.exts)
	slices.Sort(exts)
	if !slices.Equal(exts, shiftWantExts()) {
		t.Errorf("%s 扩展集合 = %v want %v", tag, exts, shiftWantExts())
	}
	if !slices.Equal(f.groups, []uint16{29, 23, 24}) {
		t.Errorf("%s groups = %v want [29 23 24]", tag, f.groups)
	}
	if !slices.Equal(f.ecpf, []uint8{0}) {
		t.Errorf("%s ecpf = %v want [0]", tag, f.ecpf)
	}
	if !slices.Equal(f.sigalgs, shiftWantSigAlgs()) {
		t.Errorf("%s sigalgs = %v want %v", tag, f.sigalgs, shiftWantSigAlgs())
	}
	if !slices.Equal(f.alpn, []string{"http/1.1"}) {
		t.Errorf("%s alpn = %v want [http/1.1]", tag, f.alpn)
	}
	if !slices.Equal(f.supportedVersions, []uint16{0x0304, 0x0303}) {
		t.Errorf("%s supported_versions = %v want [772 771]", tag, f.supportedVersions)
	}
	if f.sessionIDLen != 32 {
		t.Errorf("%s session_id len = %d want 32", tag, f.sessionIDLen)
	}
	if !f.hasSNI {
		t.Errorf("%s 缺 SNI", tag)
	}
}

// SH-TLS-01：夹具（Shift 真机抓包）本身满足 ShiftJA4 与字段清单。
func TestShiftCapturedFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/shift_client_hello.bin")
	if err != nil {
		t.Fatalf("读夹具: %v", err)
	}
	if len(raw) != 258 {
		t.Fatalf("夹具长度 = %d want 258", len(raw))
	}
	assertShiftFields(t, "fixture", parseClientHello(t, raw))
}

// SH-TLS-02：uTLS 复刻与 Shift 真机一致，且扩展顺序按 rustls 语义随机化。
func TestShiftFingerprintSpec(t *testing.T) {
	const samples = 24
	orders := map[string]bool{}
	for i := 0; i < samples; i++ {
		raw := captureClientHello(t, dialFor(t, TLSFingerprintShift))
		f := parseClientHello(t, raw)
		assertShiftFields(t, fmt.Sprintf("sample-%d", i), f)
		if f.recordLen != 258 {
			t.Errorf("sample-%d ClientHello 记录长度 = %d want 258", i, f.recordLen)
		}
		orders[f.ja3()] = true
	}
	if len(orders) < 2 {
		t.Errorf("%d 次握手只出现 %d 种扩展顺序，rustls 式随机化未生效", samples, len(orders))
	}
}

// SH-TLS-03：请求上下文覆盖只影响本次拨号；缺省仍回落 Node 官方档。
func TestShiftFingerprintContextOverride(t *testing.T) {
	d := newDialer()
	cfg := &tls.Config{InsecureSkipVerify: true, ServerName: "www.workbuddy.cn"}
	base := newTLSDialer(d, cfg, TLSFingerprintNode)

	rawShift := captureClientHello(t, func(addr string) (net.Conn, error) {
		return base(withTLSFingerprint(context.Background(), TLSFingerprintShift), "tcp", addr)
	})
	assertShiftFields(t, "ctx-shift", parseClientHello(t, rawShift))

	rawNode := captureClientHello(t, func(addr string) (net.Conn, error) {
		return base(context.Background(), "tcp", addr)
	})
	if got := parseClientHello(t, rawNode).ja4(); got != OfficialJA4 {
		t.Errorf("无上下文覆盖时 JA4 = %s want %s（默认档不得被污染）", got, OfficialJA4)
	}
}

// SH-TLS-04：账号维度档位选择矩阵（仅「对齐开启 + 确实借用」走 shift）。
func TestShiftFingerprintForAuth(t *testing.T) {
	for _, tc := range []struct {
		id      string
		align   bool
		borrow  bool
		fp      string
		wantFp  string
		wantKey bool
	}{
		{"SH-TLS-04a", true, true, "", TLSFingerprintShift, true},
		{"SH-TLS-04b", false, true, "", TLSFingerprintNode, false},
		{"SH-TLS-04c", true, false, "", TLSFingerprintNode, false},
		{"SH-TLS-04d", true, true, TLSFingerprintGo, TLSFingerprintShift, true},
		{"SH-TLS-04e", true, false, TLSFingerprintGo, TLSFingerprintGo, false},
	} {
		t.Run(tc.id, func(t *testing.T) {
			c := New()
			c.ShiftBorrowAlign = tc.align
			if tc.fp != "" {
				if err := c.SetTLSFingerprint(tc.fp); err != nil {
					t.Fatalf("SetTLSFingerprint: %v", err)
				}
			}
			a := &auth.Auth{UID: "u-shift", AccessToken: "own-at", Domain: "www.workbuddy.cn"}
			if tc.borrow {
				a.SetBorrowedAccessToken("shift-at")
			}
			if got := c.tlsFingerprintForAuth(a); got != tc.wantFp {
				t.Errorf("tlsFingerprintForAuth = %q want %q", got, tc.wantFp)
			}
			key := c.credPoolKey(a)
			if hasSuffix := len(key) >= len("|shift") && key[len(key)-len("|shift"):] == "|shift"; hasSuffix != tc.wantKey {
				t.Errorf("credPoolKey = %q，|shift 后缀=%v want %v", key, hasSuffix, tc.wantKey)
			}
		})
	}
}
