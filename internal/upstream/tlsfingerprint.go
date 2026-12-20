// tlsfingerprint.go 出站 TLS ClientHello 指纹复刻（Node 22 / OpenSSL 3.x）。
//
// 背景：请求头做到 100% 一致也只能骗过 HTTP 层——TLS 握手在 HTTP 之前就完成了。
// Go 的 crypto/tls 有自己一套固定形态（13 个 cipher、混入 X25519MLKEM768 等
// 后量子曲线、带 SCT(18) 与 status_request(5)），与官方客户端的 Node 栈完全不同，
// 现代风控先看 JA3/JA4 再看 header 时一撞就露。
//
// 真机证据（2026-11-01 抓包，MITM 记录完整 ClientHello 原始字节）：
//
//	国内 www.workbuddy.cn   JA3 71dc8c533dd919ae9f4963224a4ba8fd
//	国际 www.workbuddy.ai   JA3 71dc8c533dd919ae9f4963224a4ba8fd
//	                        JA4 t13d0a1200_5d04281c6031_b76c5ee2507d
//
// **两版完全同值**——一套 spec 覆盖 CN 与 GL，不需要按 realm 分档。
// 官方 /v2/chat/completions、/v2/report、/v3/config、billing/* 全部走这套
// （420 次握手逐字节一致）。
//
// 关键前提：官方 chat 走的是 **Node 主进程**，不是渲染器 Chromium。所以它的
// ClientHello **不带 ALPN**——这与本仓「禁 h2 治半死连接」的既有策略天然一致，
// 不存在「要指纹像 Chromium 就得分 ALPN 带 h2」的那种取舍。
//
// 渲染器另有一套 Chromium 指纹（16 cipher / 18 扩展 / ALPN=h2），本仓出站不发
// 渲染器形态的请求，故不复刻。
package upstream

import (
	"crypto/tls"
	"fmt"
	"math/rand"
	"strings"

	utls "github.com/refraction-networking/utls"
)

// TLS 指纹档位。
const (
	// TLSFingerprintNode 复刻官方 Node/OpenSSL 形态（生产默认）。
	TLSFingerprintNode = "node"
	// TLSFingerprintGo 用 crypto/tls 原生形态（排障/回滚用）。
	TLSFingerprintGo = "go"
	// TLSFingerprintShift 复刻 Shift 桌面端（Rust reqwest + rustls 0.23.43 + ring）
	// 形态，仅用于启用对齐的 Shift 借用号出站；不暴露为 upstream.tls_fingerprint
	// 配置项（配置仍只有 node / go），由借用对齐开关隐式选择。
	TLSFingerprintShift = "shift"
)

// 真机实测常量（抓包取得，用于回归断言，不是推算值）。
const (
	// OfficialJA3MD5 官方 chat 链路 ClientHello 的 JA3 md5。
	OfficialJA3MD5 = "71dc8c533dd919ae9f4963224a4ba8fd"
	// OfficialJA3 官方 chat 链路 ClientHello 的 JA3 原文。
	OfficialJA3 = "771," +
		"4865-4866-4867-49199-49195-49200-49196-49191-52393-52392-49161-49171-49162-49172-156-157-47-53," +
		"0-23-65281-10-11-35-13-51-45-43," +
		"29-23-24," +
		"0"
	// OfficialJA4 官方 chat 链路的 JA4。
	OfficialJA4 = "t13d0a1200_5d04281c6031_b76c5ee2507d"
)

// officialCipherSuites 官方 ClientHello 的 18 个 cipher，**顺序即真机顺序**。
// 与 Go 默认的差异不只是数量：TLS1.3 三个套件（0x1301/1302/1303）在这里排最前，
// 而 Go 把它们排在末尾。
var officialCipherSuites = []uint16{
	tls.TLS_AES_128_GCM_SHA256,                        // 0x1301 4865
	tls.TLS_AES_256_GCM_SHA384,                        // 0x1302 4866
	tls.TLS_CHACHA20_POLY1305_SHA256,                  // 0x1303 4867
	tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,         // 0xc02f 49199
	tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,       // 0xc02b 49195
	tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,         // 0xc030 49200
	tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,       // 0xc02c 49196
	tls.TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA256,         // 0xc027 49191
	tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256, // 0xcca9 52393
	tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,   // 0xcca8 52392
	tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA,          // 0xc009 49161
	tls.TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA,            // 0xc013 49171
	tls.TLS_ECDHE_ECDSA_WITH_AES_256_CBC_SHA,          // 0xc00a 49162
	tls.TLS_ECDHE_RSA_WITH_AES_256_CBC_SHA,            // 0xc014 49172
	tls.TLS_RSA_WITH_AES_128_GCM_SHA256,               // 0x009c 156
	tls.TLS_RSA_WITH_AES_256_GCM_SHA384,               // 0x009d 157
	tls.TLS_RSA_WITH_AES_128_CBC_SHA,                  // 0x002f 47
	tls.TLS_RSA_WITH_AES_256_CBC_SHA,                  // 0x0035 53
}

// officialSigAlgs 官方 signature_algorithms 的 9 项。
//
// JA3 看不到这组值，但 JA4 的第三段完全由它决定——少一个（ed25519/ed448/
// pss_pss 官方都不发）或多一个，JA4 立刻跑偏。所以必须逐字节照抄。
var officialSigAlgs = []utls.SignatureScheme{
	0x0403, // ecdsa_secp256r1_sha256
	0x0804, // rsa_pss_rsae_sha256
	0x0401, // rsa_pkcs1_sha256
	0x0503, // ecdsa_secp384r1_sha384
	0x0805, // rsa_pss_rsae_sha384
	0x0501, // rsa_pkcs1_sha384
	0x0806, // rsa_pss_rsae_sha512
	0x0601, // rsa_pkcs1_sha512
	0x0201, // rsa_pkcs1_sha1
}

// officialHelloSpec 复刻官方 Node/OpenSSL ClientHello。
//
// 扩展顺序即真机顺序：SNI → EMS → renegotiation → groups → ecpf →
// session_ticket → sigalgs → key_share → psk_modes → supported_versions。
// 顺序错 JA3 的扩展段就对不上（JA3 用扩展出现序，JA4 用排序后）。
func officialHelloSpec() *utls.ClientHelloSpec {
	return &utls.ClientHelloSpec{
		TLSVersMin:         tls.VersionTLS12,
		TLSVersMax:         tls.VersionTLS13,
		CipherSuites:       officialCipherSuites,
		CompressionMethods: []byte{0},
		Extensions: []utls.TLSExtension{
			&utls.SNIExtension{},                      // 0
			&utls.UtlsExtendedMasterSecretExtension{}, // 23
			&utls.RenegotiationInfoExtension{Renegotiation: utls.RenegotiateOnceAsClient}, // 65281
			&utls.SupportedCurvesExtension{Curves: []utls.CurveID{
				utls.X25519,    // 29
				utls.CurveP256, // 23
				utls.CurveP384, // 24
			}}, // 10
			&utls.SupportedPointsExtension{SupportedPoints: []byte{0}},                        // 11
			&utls.SessionTicketExtension{},                                                    // 35
			&utls.SignatureAlgorithmsExtension{SupportedSignatureAlgorithms: officialSigAlgs}, // 13
			&utls.KeyShareExtension{KeyShares: []utls.KeyShare{
				{Group: utls.X25519},
			}}, // 51
			&utls.PSKKeyExchangeModesExtension{Modes: []uint8{utls.PskModeDHE}}, // 45
			&utls.SupportedVersionsExtension{Versions: []uint16{
				tls.VersionTLS13,
				tls.VersionTLS12,
			}}, // 43
		},
	}
}

// Shift（WorkBuddy Shift 0.10.8）出站实测指纹（2026-12-21 本机抓包）。
//
// 证据来源：/Applications/WorkBuddy Shift.app/Contents/MacOS/workbuddy-shift-desktop
// 为 Rust/Tauri 二进制，依赖 reqwest 0.12.28 / 0.13.4 + hyper-rustls 0.27.9 +
// rustls 0.23.43 + ring；在隔离 HOME 下经本地代理抓取 16 次 /v2/*、/billing/*
// 的 ClientHello，全部 258 字节、字段集合一致，仅扩展顺序每次随机排列：
//
//	JA3  = 771,4866-4865-4867-49196-49195-52393-49200-49199-52392-255,
//	       13-10-11-5-0-45-51-16-35-23-43,29-23-24,0  （扩展顺序按 rustls 随机化）
//	JA4  = t13d0b0aht_61a7ad8aa9b6_867a6ff6dde3      （排序后稳定值）
//
// 字段要点：TLS1.3 cipher 顺序 1302/1301/1303；TLS1.2 仅 ECDSA/RSA GCM+CHACHA
// 共 6 个；尾部带 0x00ff（EMPTY_RENEGOTIATION_INFO_SCSV）；11 个扩展含
// status_request(5) 与 ALPN=http/1.1，不含 renegotiation_info(65281)；
// sigalgs 9 项（ECDSA 在前，无 ed25519/ed448/pss_pss）；groups 29/23/24；
// key_share 仅 X25519；supported_versions 0304/0303；pskmode DHE。
const (
	// ShiftJA4 Shift rustls 链路的 JA4（扩展排序后稳定值；JA3 因扩展随机换序而变化）。
	ShiftJA4 = "t13d0b0aht_61a7ad8aa9b6_867a6ff6dde3"
	// ShiftUA Shift 桌面端 API 请求的 User-Agent（macOS 分支，逐字节取自二进制）。
	ShiftUA = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/152.0.0.0 Safari/537.36"
)

// shiftCipherSuites rustls 0.23.43 ring 默认 cipher 顺序（含尾部 0x00ff SCSV）。
var shiftCipherSuites = []uint16{
	tls.TLS_AES_256_GCM_SHA384,                        // 0x1302
	tls.TLS_AES_128_GCM_SHA256,                        // 0x1301
	tls.TLS_CHACHA20_POLY1305_SHA256,                  // 0x1303
	tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,       // 0xc02c
	tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,       // 0xc02b
	tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256, // 0xcca9
	tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,         // 0xc030
	tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,         // 0xc02f
	tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,   // 0xcca8
	0x00ff, // TLS_EMPTY_RENEGOTIATION_INFO_SCSV
}

// shiftSigAlgs Shift ClientHello 的 signature_algorithms（顺序即真机字节序）。
var shiftSigAlgs = []utls.SignatureScheme{
	0x0503, // ecdsa_secp384r1_sha384
	0x0403, // ecdsa_secp256r1_sha256
	0x0807, // rsa_pss_pss_sha256
	0x0806, // rsa_pss_pss_sha384
	0x0805, // rsa_pss_pss_sha512
	0x0804, // rsa_pss_rsae_sha256
	0x0601, // rsa_pkcs1_sha512
	0x0501, // rsa_pkcs1_sha384
	0x0401, // rsa_pkcs1_sha256
}

// shiftExtensions 返回 Shift 的 11 个扩展（基准顺序；实际每次握手续随机洗牌）。
// 集合与参数逐字节取自抓包：status_request 5 字节 `01 0000 0000`、ALPN 仅
// http/1.1、EMS/session_ticket 空载荷、supported_versions 0304/0303、
// psk_modes 仅 DHE、key_share 仅 X25519。
func shiftExtensions() []utls.TLSExtension {
	return []utls.TLSExtension{
		&utls.SNIExtension{},
		&utls.StatusRequestExtension{},
		&utls.SupportedCurvesExtension{Curves: []utls.CurveID{
			utls.X25519,    // 29
			utls.CurveP256, // 23
			utls.CurveP384, // 24
		}},
		&utls.SupportedPointsExtension{SupportedPoints: []byte{0}},
		&utls.SignatureAlgorithmsExtension{SupportedSignatureAlgorithms: shiftSigAlgs},
		&utls.ALPNExtension{AlpnProtocols: []string{"http/1.1"}},
		&utls.ExtendedMasterSecretExtension{},
		&utls.SessionTicketExtension{},
		&utls.SupportedVersionsExtension{Versions: []uint16{
			tls.VersionTLS13,
			tls.VersionTLS12,
		}},
		&utls.PSKKeyExchangeModesExtension{Modes: []uint8{utls.PskModeDHE}},
		&utls.KeyShareExtension{KeyShares: []utls.KeyShare{
			{Group: utls.X25519},
		}},
	}
}

// shiftHelloSpec 复刻 Shift（rustls 0.23.43）ClientHello。
// rustls 默认每次连接随机化扩展顺序（抓包 16/16 顺序互异），JA3 因此逐连接变化、
// JA4（排序计算）恒为 ShiftJA4；这里同样每次洗牌，避免固定排列成为新的判别特征。
func shiftHelloSpec() *utls.ClientHelloSpec {
	exts := shiftExtensions()
	rand.Shuffle(len(exts), func(i, j int) { exts[i], exts[j] = exts[j], exts[i] })
	return &utls.ClientHelloSpec{
		TLSVersMin:         tls.VersionTLS12,
		TLSVersMax:         tls.VersionTLS13,
		CipherSuites:       shiftCipherSuites,
		CompressionMethods: []byte{0},
		Extensions:         exts,
	}
}

// useNodeFingerprint 该次拨号是否走复刻指纹。空值按生产默认（node）处理，
// 只有显式 "go" 才回退原生——回滚只需要改配置，不用改代码。
func useNodeFingerprint(fp string) bool {
	return strings.ToLower(strings.TrimSpace(fp)) != TLSFingerprintGo
}

// validateTLSFingerprint 校验配置取值，返回规范化后的值。
func validateTLSFingerprint(fp string) (string, error) {
	switch v := strings.ToLower(strings.TrimSpace(fp)); v {
	case "", TLSFingerprintNode:
		return TLSFingerprintNode, nil
	case TLSFingerprintGo:
		return TLSFingerprintGo, nil
	default:
		return "", fmt.Errorf("upstream.tls_fingerprint 取值 %q 无效（可选 node / go）", fp)
	}
}
