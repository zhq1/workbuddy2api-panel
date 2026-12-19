// credentialcleanup.go 删除账号时清理本网关持有的全部凭据痕迹。
//
// 范围严格限定为 web2api 自己管理的 auths/ 目录：
//   - 主凭证 workbuddy-<uid>.json
//   - 备份凭证 workbuddy-<uid>.json.bak（含明文 refresh token，必须一起删）
//   - .transfer-backups/*/manifest.json 中该 uid 的条目（只删记录，不动别的账号）
//
// 不碰客户端凭据（~/.workbuddy/auth、经典 CodeBuddyExtension 目录、Shift home）：
// 那些属于官方客户端登录态，删掉会直接把用户踢下线，不是网关的职责。
package panel

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// removeAccountCredentials 删除 uid 对应的所有本地凭据文件与备份记录。
// filePath 为 Pool 返回的凭证文件路径（可能为空），authDir 为兜底扫描目录。
// 返回实际删除的路径清单与非致命错误清单（调用方应一并反馈给用户）。
func removeAccountCredentials(uid, filePath, authDir string) (removed []string, errs []string) {
	// uid 来自 HTTP 路径参数：禁止路径分隔符，避免拼接越出 auths 目录。
	if uid == "" || strings.ContainsAny(uid, `/\`) || uid == "." || uid == ".." {
		return nil, []string{"invalid uid"}
	}

	candidates := make(map[string]struct{})
	add := func(p string) {
		if p != "" {
			candidates[filepath.Clean(p)] = struct{}{}
		}
	}
	add(filePath)
	if filePath != "" {
		add(filePath + ".bak")
	}

	dir := authDir
	if filePath != "" {
		dir = filepath.Dir(filePath)
	}
	if dir != "" {
		for _, suffix := range []string{".json", ".json.bak"} {
			add(filepath.Join(dir, "workbuddy-"+uid+suffix))
		}
	}

	// 目录内同 uid 的其它命名（大小写/后缀差异）也一并扫，避免漏删。
	if entries, err := os.ReadDir(dir); err == nil {
		prefix := "workbuddy-" + uid
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if strings.HasPrefix(name, prefix) && (strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".bak")) {
				add(filepath.Join(dir, name))
			}
		}
	}

	for p := range candidates {
		err := os.Remove(p)
		if err == nil {
			removed = append(removed, p)
			continue
		}
		if !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Sprintf("删除 %s 失败: %v", p, err))
		}
	}

	removed = append(removed, pruneTransferBackups(dir, uid)...)
	return removed, errs
}

// pruneTransferBackups 从导入备份清单里剔除该 uid 的条目。
// 复用 import.go 的 transferBackupManifest / transferBackupEntry，保持回滚兼容。
// 清单损坏或不可写时静默跳过：这只是审计记录，不是凭据本体。
// 返回被改写的 manifest 路径清单。
func pruneTransferBackups(authDir, uid string) (changed []string) {
	if authDir == "" {
		return nil
	}
	root := filepath.Join(authDir, ".transfer-backups")
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(root, e.Name(), "manifest.json")
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var m transferBackupManifest
		if err := json.Unmarshal(raw, &m); err != nil {
			continue
		}
		kept := m.Entries[:0]
		hit := false
		for _, item := range m.Entries {
			if item.UID == uid {
				hit = true
				continue
			}
			kept = append(kept, item)
		}
		if !hit {
			continue
		}
		m.Entries = kept
		out, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			continue
		}
		if err := os.WriteFile(p, append(out, '\n'), 0o644); err != nil {
			continue
		}
		changed = append(changed, p)
	}
	return changed
}
