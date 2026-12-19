// desktopdetect.go 官方客户端登录自动检测扫描器。
//
// 目标：以最低系统占用来判断「池内某 uid 此刻是否正被本机 WorkBuddy 官方客户端
// 登录使用」，命中则冻结该号在本网关的全部操作（选号 + 签到/保活/余额/活跃/
// 旅行/成长/配额扫描），避免上游识别为单账号多点激活而强制退出/禁言。
//
// 信号链（每轮，默认 20s）：
//  1. 进程门控：Unix 用 pgrep -f，Windows 用 tasklist 查 WorkBuddy.exe。
//     未运行 = 客户端没开 → 全量解冻；检测命令自身错误 fail-safe 保持不动。
//  2. 认证文件：按平台候选路径 stat，mtime 未变则不读内容（常态近零磁盘 I/O）；
//     多候选取 mtime 最新且解析出有效 uid 的那个（新版 ~/.workbuddy 与经典
//     CodeBuddyExtension 并存时正确识别当前在用账号）。
//  3. uid 比对：认证 uid 命中池内账号 → 只冻结该 uid（SyncDesktopHold 差异驱动）；
//     token 过期或 uid 为空 → 视为无在用账号，全量解冻。
//
// 冻结态写入 pool 的 desktopHeld 内存位（不落盘）；进程退出/切号自动清除。
// 所有状态变化差异驱动——无变化既不写内存也不打日志。
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/misakano7545/workbuddy2api-panel/internal/logfmt"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
)

// 认证文件相对路径：新版统一目录 + 经典 Electron user-data 目录。
const (
	desktopDetectDefaultAuthFile = "workbuddy-desktop.info"
	desktopDetectAIAuthFile      = "workbuddy-desktop-ai.info"
	desktopDetectNewAuthRel      = ".workbuddy/auth"
	desktopDetectClassicAuthRel  = "CodeBuddyExtension/Data/Public/auth"
)

// clientAuthSnapshot 只解析检测所需字段，不碰加密的 token 字段。
type clientAuthSnapshot struct {
	Account struct {
		UID string `json:"uid"`
	} `json:"account"`
	Auth struct {
		ExpiresAt       int64 `json:"expiresAt"`       // 毫秒时间戳；0 或缺失按未过期处理（不同版本字段可能缺）
		LastRefreshTime int64 `json:"lastRefreshTime"` // 最近一次 token 刷新时刻（毫秒）≈ 最近登录/活跃时刻
	} `json:"auth"`
}

// desktopAuthCacheEntry 单个认证路径的 mtime 缓存。空 uid（过期/登出）也缓存，
// 避免 mtime 未变时反复读盘。
type desktopAuthCacheEntry struct {
	mtime time.Time
	uid   string
	valid bool
}

// desktopHoldCache 扫描器内存缓存：避免每轮重复 stat 后仍读同样的文件内容。
type desktopHoldCache struct {
	byPath       map[string]desktopAuthCacheEntry
	lastWarnText string // 去重 WARN：同一错误连续出现只打一次
}

// desktopProcProbe 平台无关的进程探测描述。命令与解析函数由 build-tag 文件提供，
// 解析逻辑本身在公共文件，便于在任意开发机上用假输出做全平台用例。
type desktopProcProbe struct {
	Command string
	Args    []string
	Parse   func(out []byte, err error) (bool, error)
}

// desktopProcRunner 可替换的命令执行器（测试注入假结果，不依赖真机 pgrep/tasklist）。
var desktopProcRunner = func(probe desktopProcProbe) ([]byte, error) {
	return exec.Command(probe.Command, probe.Args...).Output()
}

// startDesktopHoldDetect 启动后台检测 goroutine。配置关闭时直接返回，零 goroutine。
func startDesktopHoldDetect(ctx context.Context, cfg *Config, p *pool.Pool) {
	if !cfg.Pool.DesktopDetect.Enabled {
		p.SetHoldReady(true) // 无自动检测，就绪门无意义，立即放行
		log.Printf("desktop-detect: 已禁用（pool.desktop_detect.enabled=false），退回纯手动标记模式")
		return
	}
	authFiles := desktopDetectAuthFiles(cfg)
	interval := time.Duration(cfg.Pool.DesktopDetect.IntervalSeconds) * time.Second
	probe := desktopDetectProcProbe(cfg)

	p.SetHoldReady(false) // 首检完成前所有主动上游操作停手（防重启空白期双续期）
	d := &desktopHoldDetector{
		pool:      p,
		authFiles: authFiles,
		probe:     probe,
		interval:  interval,
	}
	// 同步首检：必须在调度器/网关发包前拿到确定结论。成功（含「客户端未运行」
	// 这一确定结论）才放行；命令失败/文件损坏则保持门关闭，fail-safe。
	if d.tick() {
		p.SetHoldReady(true)
		log.Printf("desktop-detect: 首检完成，冻结判定就绪 interval=%s auth=%v proc=%q（纯内存无磁盘写）",
			interval, authFiles, desktopProcCommandLine(probe))
	} else {
		log.Printf("desktop-detect: 首检失败，冻结判定未就绪——全部主动任务/选号暂停直至检测成功")
	}
	go d.loop(ctx)
}

type desktopHoldDetector struct {
	pool      *pool.Pool
	authFile  string // 单文件覆盖（兼容旧调用与测试）
	authFiles []string
	probe     desktopProcProbe
	interval  time.Duration
	cache     desktopHoldCache
}

func (d *desktopHoldDetector) loop(ctx context.Context) {
	// 启动即检测一次，不等第一个 tick（进程已登录时立即冻结）。
	d.tick()
	t := time.NewTicker(d.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.tick()
		}
	}
}

// tick 执行一轮检测，返回本轮是否拿到确定结论。false 时不改变冻结态，
// 调用方（首检）据此保持 holdReady=false，避免未知状态下放行主动任务。
func (d *desktopHoldDetector) tick() bool {
	// 1) 进程门控。
	running, err := desktopProcessRunning(d.probe)
	if err != nil {
		// 探测命令本身失败：保持现状不动，避免误解冻正在用的号。
		d.warnOnce("进程检测失败: " + err.Error())
		return false
	}
	if !running {
		d.clearWarn()
		d.applyActive(nil) // 客户端未运行 → 全量解冻
		return true
	}

	// 2) 认证文件：stat + 每路径 mtime 缓存。
	uid, err := d.readActiveUID()
	if err != nil {
		// 文件损坏/读取失败：保持现状（不误解冻），仅在首次 WARN。
		d.warnOnce("认证文件读取失败: " + err.Error())
		return false
	}
	if uid == "" {
		d.applyActive(nil)
		return true
	}
	d.applyActive(map[string]bool{uid: true})
	return true
}

// applyActive 把检测到的在用 uid 集合同步到 pool，并打差异日志。
func (d *desktopHoldDetector) applyActive(active map[string]bool) {
	held, freed := d.pool.SyncDesktopHold(active)
	for _, uid := range held {
		log.Printf("desktop-detect: 自动冻结 %s（官方客户端登录，选号+全部自动任务停手）", d.label(uid))
	}
	for _, uid := range freed {
		log.Printf("desktop-detect: 自动恢复 %s（客户端退出或已切换账号）", d.label(uid))
	}
}

func (d *desktopHoldDetector) label(uid string) string {
	st, _ := d.pool.Status(uid)
	return logfmt.Label(uid, st.Nickname)
}

// detectorAuthFiles 取候选路径：显式 authFiles > 单文件 authFile > 平台默认。
func (d *desktopHoldDetector) detectorAuthFiles() []string {
	if len(d.authFiles) > 0 {
		return d.authFiles
	}
	if d.authFile != "" {
		return []string{d.authFile}
	}
	return desktopDefaultAuthFilePaths()
}

// groupAuthFilesByDir 按所在目录分组，保持输入顺序（新版目录在前）。
// 一组 = 一个客户端版本的认证目录；不同组的 uid 代表不同客户端世代，
// 绝不能混在一起按 mtime 取"最新"——旧目录的历史会话可能未过期但早已不用。
func groupAuthFilesByDir(files []string) [][]string {
	var groups [][]string
	idx := make(map[string]int, len(files))
	for _, f := range files {
		dir := filepath.Dir(f)
		i, ok := idx[dir]
		if !ok {
			i = len(groups)
			idx[dir] = i
			groups = append(groups, nil)
		}
		groups[i] = append(groups[i], f)
	}
	return groups
}

// readActiveUID 读当前登录 uid。候选先按认证目录分组（新版优先）：
//   - 只对"最高优先级且目录内有文件"的组判定，组内按 mtime 取最新有效 uid；
//   - 高优先级组的文件存在但损坏/读取失败/uid 空时，绝不降级到低优先级组，
//     而是返回错误（fail-safe 保持现状）或确定无登录（全解冻）。经典目录常残留
//     数月前未过期的历史会话，降级会把历史账号误判为"当前在用"并错误冻结。
//   - 仅当高优先级目录本身不存在（旧版客户端从未创建）时才降级到下一组；
//     目录存在但候选文件全无（登出清理）视为确定无登录，不降级读历史残留。
//
// mtime 未变直接返回缓存值（零读盘）。无任何候选文件返回空 uid（客户端已登出）。
func (d *desktopHoldDetector) readActiveUID() (string, error) {
	type candidate struct {
		path  string
		mtime time.Time
	}
	var firstErr error
	for _, group := range groupAuthFilesByDir(d.detectorAuthFiles()) {
		var cands []candidate
		groupHasFile := false
		for _, f := range group {
			st, err := os.Stat(f)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				groupHasFile = true
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			groupHasFile = true
			cands = append(cands, candidate{f, st.ModTime()})
		}
		if !groupHasFile {
			// 目录存在但候选文件全无 = 客户端已登出并清理了 auth 文件。
			// 此时经典目录常残留数月前的历史会话（expiresAt 未过期），
			// 降级会把历史账号误判为"当前在用"并错误冻结。
			// 只有目录本身不存在（旧版客户端从未创建）才允许降级。
			if st, err := os.Stat(filepath.Dir(group[0])); err == nil && st.IsDir() {
				d.clearWarn()
				return "", nil
			}
			continue // 目录不存在 → 降级到下一组
		}
		// 本组已有文件：只在本组判定，绝不降级。
		sort.Slice(cands, func(i, j int) bool { return cands[i].mtime.After(cands[j].mtime) })
		for _, c := range cands {
			if e, ok := d.cache.byPath[c.path]; ok && e.valid && e.mtime.Equal(c.mtime) {
				if e.uid != "" {
					d.clearWarn()
					return e.uid, nil
				}
				continue
			}
			raw, err := os.ReadFile(c.path)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			var snap clientAuthSnapshot
			if err := json.Unmarshal(raw, &snap); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			uid := snap.Account.UID
			// token 过期：字段非 0 且已过去 → 不认为在用。
			if uid != "" && snap.Auth.ExpiresAt > 0 && snap.Auth.ExpiresAt < time.Now().UnixMilli() {
				uid = ""
			}
			if d.cache.byPath == nil {
				d.cache.byPath = make(map[string]desktopAuthCacheEntry)
			}
			d.cache.byPath[c.path] = desktopAuthCacheEntry{mtime: c.mtime, uid: uid, valid: true}
			if uid != "" {
				d.clearWarn()
				return uid, nil
			}
		}
		// 组内文件存在但无有效 uid：确定无登录 / 读取失败，均不降级。
		if firstErr != nil {
			return "", firstErr
		}
		d.clearWarn()
		return "", nil
	}
	if firstErr != nil {
		return "", firstErr
	}
	d.clearWarn()
	return "", nil
}

// warnOnce 同一错误文本只打一次 WARN，状态恢复后重置（避免每轮刷屏）。
func (d *desktopHoldDetector) warnOnce(msg string) {
	if d.cache.lastWarnText == msg {
		return
	}
	d.cache.lastWarnText = msg
	log.Printf("WARN: desktop-detect: %s（本轮保持现状，fail-safe）", msg)
}

func (d *desktopHoldDetector) clearWarn() {
	d.cache.lastWarnText = ""
}

// desktopProcessRunning 执行平台探测并按约定解析结果。
func desktopProcessRunning(probe desktopProcProbe) (bool, error) {
	if probe.Command == "" || probe.Parse == nil {
		return false, errors.New("进程探测未初始化")
	}
	out, err := desktopProcRunner(probe)
	return probe.Parse(out, err)
}

// parsePgrepResult Unix pgrep：0=在跑，1=无匹配（正常），2=系统错误。
func parsePgrepResult(_ []byte, err error) (bool, error) {
	if err == nil {
		return true, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		switch ee.ExitCode() {
		case 1:
			return false, nil
		case 2:
			return false, errors.New("pgrep 语法/系统错误")
		}
	}
	return false, err
}

// parseTasklistResult Windows tasklist CSV：命中映像名=在跑；"No tasks"=未跑；
// 其他错误 fail-safe 返回 error。name 大小写不敏感。
func parseTasklistResult(out []byte, err error, name string) (bool, error) {
	lower := bytes.ToLower(out)
	if bytes.Contains(lower, []byte("no tasks are running")) ||
		bytes.Contains(out, []byte("没有运行的任务")) {
		return false, nil
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 && len(bytes.TrimSpace(out)) == 0 {
			return false, nil
		}
		return false, fmt.Errorf("tasklist 检测失败: %w", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.SplitN(line, ",", 2)
		image := strings.Trim(strings.TrimSpace(fields[0]), `"`)
		if strings.EqualFold(image, name) {
			return true, nil
		}
	}
	return false, nil
}

func desktopProcCommandLine(probe desktopProcProbe) string {
	if probe.Command == "" {
		return ""
	}
	return strings.Join(append([]string{probe.Command}, probe.Args...), " ")
}

type desktopAuthDir struct {
	base string
	rel  string
}

// desktopDetectAuthFiles 解析候选认证文件：显式配置优先，否则按平台默认列表。
func desktopDetectAuthFiles(cfg *Config) []string {
	if f := strings.TrimSpace(cfg.Pool.DesktopDetect.AuthFile); f != "" {
		return []string{f}
	}
	return desktopDefaultAuthFilePaths()
}

// desktopDefaultAuthFilePaths 三端默认候选路径（去重、保序）：
//   - 所有平台：新版 <home>/.workbuddy/auth/
//   - macOS：经典 ~/Library/Application Support/CodeBuddyExtension/Data/Public/auth/
//   - Windows：经典 %LOCALAPPDATA% 与 %APPDATA% 下同名目录（两处都探）
//   - Linux：经典 $XDG_CONFIG_HOME（回落 ~/.config）下同名目录
func desktopDefaultAuthFilePaths() []string {
	home, _ := os.UserHomeDir()
	var dirs []desktopAuthDir
	if home != "" {
		dirs = append(dirs, desktopAuthDir{home, desktopDetectNewAuthRel})
	} else {
		dirs = append(dirs, desktopAuthDir{".", desktopDetectNewAuthRel})
	}

	classicRel := filepath.FromSlash(desktopDetectClassicAuthRel)
	switch runtime.GOOS {
	case "windows":
		local := os.Getenv("LOCALAPPDATA")
		if local == "" && home != "" {
			local = filepath.Join(home, "AppData", "Local")
		}
		roaming := os.Getenv("APPDATA")
		if roaming == "" && home != "" {
			roaming = filepath.Join(home, "AppData", "Roaming")
		}
		dirs = append(dirs, desktopAuthDir{local, classicRel}, desktopAuthDir{roaming, classicRel})
	case "darwin":
		if home != "" {
			dirs = append(dirs, desktopAuthDir{filepath.Join(home, "Library", "Application Support"), classicRel})
		}
	default:
		xdg := os.Getenv("XDG_CONFIG_HOME")
		if xdg == "" && home != "" {
			xdg = filepath.Join(home, ".config")
		}
		dirs = append(dirs, desktopAuthDir{xdg, classicRel})
	}

	var out []string
	seen := make(map[string]bool)
	for _, d := range dirs {
		if d.base == "" {
			continue
		}
		for _, name := range []string{desktopDetectDefaultAuthFile, desktopDetectAIAuthFile} {
			p := filepath.Join(d.base, d.rel, name)
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// desktopDetectProcMatch 返回进程匹配覆写（配置优先，空则用平台默认）。
func desktopDetectProcMatch(cfg *Config) string {
	return strings.TrimSpace(cfg.Pool.DesktopDetect.ProcMatch)
}
