// credential_residue.go 凭据残留清单与手动清理。
//
// 删除账号时 accountRemove 会调 removeAccountCredentials 清掉本网关持有的全部
// 凭据痕迹。但历史版本删号没清干净、手工拷入、导入回滚失败都会留下孤儿文件：
//   - workbuddy-<uid>.json      主凭证（池外即为孤儿）
//   - workbuddy-<uid>.json.bak  备份凭证（含明文 refresh token）
//   - .transfer-backups/*/manifest.json 里的 uid 条目
//
// 本文件提供两个面板 API：
//
//	GET  /panel/api/credential_residue      列出所有残留 uid（池内/池外都列）
//	POST /panel/api/credential_residue/clean 按 uid 清理；池内号保留主凭证，
//	     池外号（已删除）主凭证 + bak + 备份条目全清。
//
// 不碰官方客户端凭据（~/.workbuddy/auth、Classic 目录、Shift home）。
package panel

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// credentialResidue 单个 uid 的残留汇总。
type credentialResidue struct {
	UID         string   `json:"uid"`
	InPool      bool     `json:"in_pool"`
	Files       []string `json:"files"`        // authDir 内的 basename
	BackupCount int      `json:"backup_count"` // 命中几份导入备份清单
}

// residueFiles 收集 uid 在 authDir 内的所有残留文件 basename。
// 命名匹配与 removeAccountCredentials 一致：workbuddy-<uid> 前缀 + .json/.bak 后缀。
func residueFiles(authDir, uid string) []string {
	if authDir == "" || uid == "" || strings.ContainsAny(uid, `/\`) {
		return nil
	}
	entries, err := os.ReadDir(authDir)
	if err != nil {
		return nil
	}
	prefix := "workbuddy-" + uid
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, prefix) && (strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".bak")) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// residueBackupCount 统计 uid 出现在几份导入备份清单里。
func residueBackupCount(authDir, uid string) int {
	if authDir == "" || uid == "" {
		return 0
	}
	root := filepath.Join(authDir, ".transfer-backups")
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, e.Name(), "manifest.json"))
		if err != nil {
			continue
		}
		var m transferBackupManifest
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		for _, item := range m.Entries {
			if item.UID == uid {
				n++
				break
			}
		}
	}
	return n
}

// scanCredentialResidues 扫描 authDir 内所有有残留痕迹的 uid。
// uid 来源：authDir 内的 workbuddy-<uid>.json / .bak 文件名 + 导入备份清单 entries。
func scanCredentialResidues(authDir string, inPool func(string) bool) []credentialResidue {
	byUID := map[string]struct{}{}
	if entries, err := os.ReadDir(authDir); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if !strings.HasPrefix(name, "workbuddy-") {
				continue
			}
			if !strings.HasSuffix(name, ".json") && !strings.HasSuffix(name, ".bak") {
				continue
			}
			rest := strings.TrimPrefix(name, "workbuddy-")
			rest = strings.TrimSuffix(rest, ".json.bak")
			rest = strings.TrimSuffix(rest, ".bak")
			rest = strings.TrimSuffix(rest, ".json")
			if rest != "" {
				byUID[rest] = struct{}{}
			}
		}
	}
	root := filepath.Join(authDir, ".transfer-backups")
	if entries, err := os.ReadDir(root); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(root, e.Name(), "manifest.json"))
			if err != nil {
				continue
			}
			var m transferBackupManifest
			if json.Unmarshal(raw, &m) != nil {
				continue
			}
			for _, item := range m.Entries {
				if item.UID != "" {
					byUID[item.UID] = struct{}{}
				}
			}
		}
	}

	out := make([]credentialResidue, 0, len(byUID))
	for uid := range byUID {
		out = append(out, credentialResidue{
			UID:         uid,
			InPool:      inPool != nil && inPool(uid),
			Files:       residueFiles(authDir, uid),
			BackupCount: residueBackupCount(authDir, uid),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UID < out[j].UID })
	return out
}

// cleanResidueFiles 清理 uid 残留。
// keepPrimary=true（池内号）：保留 workbuddy-<uid>.json 主凭证，只删 .bak 与其它变体。
// keepPrimary=false（池外已删号）：主凭证 + bak + 备份条目全清。
func cleanResidueFiles(authDir, uid string, keepPrimary bool) (removed []string, errs []string) {
	if authDir == "" || uid == "" || strings.ContainsAny(uid, `/\`) || uid == "." || uid == ".." {
		return nil, []string{"invalid uid"}
	}
	entries, err := os.ReadDir(authDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, []string{err.Error()}
	}
	prefix := "workbuddy-" + uid
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, prefix) || (strings.HasSuffix(name, ".json") == false && !strings.HasSuffix(name, ".bak")) {
			continue
		}
		if keepPrimary && strings.HasSuffix(name, ".json") && !strings.HasSuffix(name, ".bak") {
			continue // 池内号保留主凭证
		}
		p := filepath.Join(authDir, name)
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, "删除 "+name+" 失败: "+err.Error())
			continue
		}
		removed = append(removed, name)
	}
	removed = append(removed, pruneTransferBackups(authDir, uid)...)
	return removed, errs
}

// credentialResidueList 列出所有残留 uid。
func (p *Panel) credentialResidueList(w http.ResponseWriter, r *http.Request) {
	authDir := p.cfg.AuthDir
	list := scanCredentialResidues(authDir, func(uid string) bool {
		return p.cfg.Pool.AuthByUID(uid) != nil
	})
	writeJSON(w, http.StatusOK, map[string]any{"residues": list, "count": len(list)})
}

// credentialResidueClean 按 uid 清理残留。
func (p *Panel) credentialResidueClean(w http.ResponseWriter, r *http.Request) {
	var req struct {
		UID string `json:"uid"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	uid := strings.TrimSpace(req.UID)
	if uid == "" || strings.ContainsAny(uid, `/\`) || uid == "." || uid == ".." {
		writeErr(w, http.StatusBadRequest, "invalid uid")
		return
	}
	// 与目录热重载串行化：避免「刚清完 .bak，重载又把池对齐回来」的交错。
	p.proxyAccountMu.Lock()
	defer p.proxyAccountMu.Unlock()
	p.reloadMu.Lock()
	defer p.reloadMu.Unlock()

	inPool := p.cfg.Pool.AuthByUID(uid) != nil
	removed, errs := cleanResidueFiles(p.cfg.AuthDir, uid, inPool)
	log.Printf("panel: 清理凭据残留 uid=%s in_pool=%v 删除 %d 处: %v", uid, inPool, len(removed), removed)
	resp := map[string]any{
		"ok": true, "uid": uid, "in_pool": inPool,
		"removed": removed, "kept_primary": inPool,
	}
	if len(errs) > 0 {
		resp["cleanup_errors"] = errs
	}
	writeJSON(w, http.StatusOK, resp)
}
