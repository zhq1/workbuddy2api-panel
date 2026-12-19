// revoke_reattach.go 重登后的 profile 代次接回。
//
// 上游 revoke 后旧 RT family 不可逆；用户重新登录后，新 RT 有新的 jti 代次。
// 本接口只做一件事：把新代次写回 Shift 的 credential-owner.json，让 owner 闸门
// 不再拿旧代次否定新凭证。绝不改 session_links.json，绝不猜目标账号：必须按
// uid 从 session_links.json 找到 accountId；找不到就报错，不写任何文件。
package panel

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/upstream"
)

type revokeReattachRequest struct {
	Confirm bool   `json:"confirm"`
	Owner   string `json:"owner,omitempty"`
}

type revokeReattachResult struct {
	OK          bool     `json:"ok"`
	UID         string   `json:"uid"`
	AccountIDs  []string `json:"account_ids"`
	Owner       string   `json:"owner"`
	JTIPrefix   string   `json:"jti_prefix"`
	RevokeClear bool     `json:"revoke_cleared"`
}

type shiftLinksForReattach struct {
	Groups []struct {
		Members []struct {
			AccountID string `json:"accountId"`
			UID       string `json:"uid"`
		} `json:"members"`
	} `json:"groups"`
}

// accountRevokeReattach 在用户确认已重新登录后接回新代次。
// owner 为空 = 保留原 owner（最安全）；显式 "web2api" = 该号已改为独占。
func (p *Panel) accountRevokeReattach(w http.ResponseWriter, r *http.Request) {
	uid := strings.TrimSpace(r.PathValue("uid"))
	if uid == "" {
		writeErr(w, http.StatusBadRequest, "uid 不能为空")
		return
	}
	var req revokeReattachRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体必须是 JSON")
		return
	}
	if !req.Confirm {
		writeErr(w, http.StatusBadRequest, "必须确认已重新登录（confirm=true）")
		return
	}
	if p.cfg.Pool == nil {
		writeErr(w, http.StatusServiceUnavailable, "账号池未配置")
		return
	}
	a := p.cfg.Pool.AuthByUID(uid)
	if a == nil {
		writeErr(w, http.StatusNotFound, "账号不在池中")
		return
	}
	prefix := upstream.RefreshTokenJTIPrefix(a.RefreshTokenValue())
	if prefix == "" {
		writeErr(w, http.StatusBadRequest, "当前 refresh token 不含 JWT jti，无法计算代次")
		return
	}
	if strings.TrimSpace(p.cfg.ReattachShiftDir) == "" {
		writeErr(w, http.StatusBadRequest, "未配置 Shift profile 目录（pool.refresh_owner_gate.shift_dir）")
		return
	}

	ids, owner, err := reattachShiftProfile(p.cfg.ReattachShiftDir, uid, prefix, strings.TrimSpace(req.Owner))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	cleared := p.cfg.Pool.ClearRevokeBlocked(uid)
	p.cfg.Pool.ClearSessionDead(uid)
	log.Printf("panel: 账号 %s revoke 接回完成 account_ids=%v owner=%s jti=%s revoke_cleared=%v",
		uid, ids, owner, prefix, cleared)
	writeJSON(w, http.StatusOK, revokeReattachResult{
		OK: true, UID: uid, AccountIDs: ids, Owner: owner,
		JTIPrefix: prefix, RevokeClear: cleared,
	})
}

// reattachShiftProfile 只写 credential-owner.json；session_links.json 只读。
// 返回命中的 accountId 列表与实际写入的 owner。
func reattachShiftProfile(dir, uid, prefix, owner string) ([]string, string, error) {
	var links shiftLinksForReattach
	if _, err := readOptionalJSONFile(filepath.Join(dir, "session_links.json"), &links); err != nil {
		return nil, "", fmt.Errorf("读取 session_links.json 失败: %w", err)
	}
	ids := make([]string, 0, 1)
	seen := make(map[string]bool)
	for _, grp := range links.Groups {
		for _, m := range grp.Members {
			if m.UID != uid || m.AccountID == "" || seen[m.AccountID] {
				continue
			}
			seen[m.AccountID] = true
			ids = append(ids, m.AccountID)
		}
	}
	if len(ids) == 0 {
		return nil, "", fmt.Errorf("session_links.json 中没有 uid=%s 的 accountId，拒绝猜写", uid)
	}

	path := filepath.Join(dir, "credential-owner.json")
	doc := map[string]any{"schemaVersion": 1, "accounts": map[string]any{}}
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, "", fmt.Errorf("读取 credential-owner.json 失败: %w", err)
	}
	if err == nil {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, "", fmt.Errorf("credential-owner.json 损坏，拒绝覆盖: %w", err)
		}
	}
	accounts, ok := doc["accounts"].(map[string]any)
	if !ok {
		accounts = map[string]any{}
		doc["accounts"] = accounts
	}

	now := time.Now().UnixMilli()
	appliedOwner := owner
	for _, id := range ids {
		entry, ok := accounts[id].(map[string]any)
		if !ok {
			entry = map[string]any{}
		}
		entry["generation"] = ownerGeneration(entry["generation"]) + 1
		entry["rtJtiPrefix"] = prefix
		entry["updatedAt"] = now
		entry["updatedBy"] = "web2api-revoke-reattach"
		entry["reason"] = "relogin"
		if owner != "" {
			entry["owner"] = owner
		} else if _, exists := entry["owner"]; !exists {
			entry["owner"] = ""
			appliedOwner = ""
		} else {
			appliedOwner = fmt.Sprint(entry["owner"])
		}
		accounts[id] = entry
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, "", err
	}
	if err := writeJSONWithBackup(path, out); err != nil {
		return nil, "", fmt.Errorf("写入 credential-owner.json 失败: %w", err)
	}
	return ids, appliedOwner, nil
}

func ownerGeneration(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	default:
		return 0
	}
}

func readOptionalJSONFile(path string, dst any) (bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	return true, nil
}

// writeJSONWithBackup 写前备份、失败回滚。临时文件与备份都在同目录，
// 保证 rename 是原子操作；备份文件不参与任何运行期判定，仅供人工回滚。
func writeJSONWithBackup(path string, data []byte) error {
	mode := os.FileMode(0o600)
	var original []byte
	hasOriginal := false
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
		original, err = os.ReadFile(path)
		if err != nil {
			return err
		}
		hasOriginal = true
		backup := fmt.Sprintf("%s.bak-web2api-%d", path, time.Now().UnixNano())
		if err := os.WriteFile(backup, original, mode); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	tmp := path + ".tmp-web2api"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		if hasOriginal {
			_ = os.WriteFile(path, original, mode)
		}
		return err
	}
	return nil
}
