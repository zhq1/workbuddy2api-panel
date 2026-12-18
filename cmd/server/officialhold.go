package main

import (
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/misakano7545/workbuddy2api-panel/internal/logfmt"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
)

// officialHoldDir 解析标记目录：显式配置了就用它，否则落 <state_file 同级>/official_hold。
// state_file 为空时退回当前目录。返回的恒为非空绝对路径意图（不强制 Abs，尊重相对配置）。
func officialHoldDir(cfg *Config) string {
	if d := strings.TrimSpace(cfg.Pool.OfficialHold.Dir); d != "" {
		return d
	}
	dir := filepath.Dir(cfg.StateFile)
	if dir == "" || dir == "." {
		return "official_hold"
	}
	return filepath.Join(dir, "official_hold")
}

// initOfficialHold 启动时做**一次**只读对账，把磁盘标记文件里记录的占用态回填到
// 内存。此后运行期不再轮询磁盘：冻结/恢复由面板 API 直接改 pool 内存态，变化
// 只经 pool 既有 dirty 防抖写 state.json（5s 一次，且无变化不写）。
//
// 目录不存在是首次部署常态：不创建目录、不写任何文件，静默按无人占用处理。
// 需要兼容「外部脚本 touch/rm 标记文件」的旧工作流时，调一次
// POST /panel/api/official_hold/scan 按需对账即可。
func initOfficialHold(cfg *Config, p *pool.Pool) {
	if !cfg.Pool.OfficialHold.Enabled {
		return
	}
	dir := officialHoldDir(cfg)
	held, freed := scanOfficialHoldOnce(dir, p)
	log.Printf("official-hold: 已启用（内存态，无磁盘轮询）dir=%s 启动对账 held=%d freed=%d；运行期请用面板 API 设置/解除占用", dir, len(held), len(freed))
}

func scanOfficialHoldOnce(dir string, p *pool.Pool) (held, freed []string) {
	// 目录不存在时直接跳过：不建目录、不产生写盘。
	if _, err := os.Stat(dir); err != nil {
		return nil, nil
	}
	held, freed, err := p.ScanOfficialHoldDir(dir)
	if err != nil {
		log.Printf("WARN: official-hold: 启动对账读目录失败 dir=%s: %v（本轮按无人占用处理）", dir, err)
	}
	for _, uid := range held {
		st, _ := p.Status(uid)
		log.Printf("official-hold: 冻结 %s（启动对账：选号+签到+保活+余额+活跃+旅行+成长+配额扫描全停）", logfmt.Label(uid, st.Nickname))
	}
	for _, uid := range freed {
		st, _ := p.Status(uid)
		log.Printf("official-hold: 恢复 %s（启动对账：标记缺失）", logfmt.Label(uid, st.Nickname))
	}
	return held, freed
}
