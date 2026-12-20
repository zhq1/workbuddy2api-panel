package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// 覆盖矩阵 CFG-DEF-01：面板 CFG_MAP 的每一个设置项都必须在「预设默认值」里
// 有对应键（哪怕值为空/0/false），否则「恢复默认值」会静默跳过该项。
// 用例编号 CFG-DEF-01 | 场景 新增设置项漏配默认值 | 输入 app.js + Default() |
// 预期 全部字段可解析 | 实际 见下方断言 | 覆盖目标 设置项默认值完整性
func TestCFGMapCoveredByPresetDefaults(t *testing.T) {
	defaults, err := defaultConfigMap()
	if err != nil {
		t.Fatal(err)
	}
	js, err := os.ReadFile("../../internal/panel/app.js")
	if err != nil {
		t.Fatal(err)
	}
	block := string(js)
	start := strings.Index(block, "const CFG_MAP = {")
	if start >= 0 {
		end := strings.Index(block[start:], "\n};")
		if end > 0 {
			block = block[start : start+end]
		}
	}
	// name: ['a', 'b', 'c'] —— CFG_MAP 的每条映射。
	re := regexp.MustCompile(`\b([a-z0-9_]+):\s*\[((?:'[^']+'\s*,\s*)*'[^']+')\]`)
	missing := []string{}
	for _, m := range re.FindAllStringSubmatch(block, -1) {
		name := m[1]
		keys := regexp.MustCompile(`'([^']+)'`).FindAllStringSubmatch(m[2], -1)
		var cur any = defaults
		for _, k := range keys {
			mm, ok := cur.(map[string]any)
			if !ok {
				missing = append(missing, name)
				break
			}
			cur, ok = mm[k[1]]
			if !ok {
				missing = append(missing, name)
				break
			}
		}
	}
	if len(missing) > 0 {
		t.Fatalf("这些设置项在预设默认值里缺键: %s", strings.Join(missing, ", "))
	}
}

// 覆盖矩阵 CFG-DEF-02：恢复默认值不得改动 api_key/listen（前端白名单常量）。
func TestRestoreKeepFieldsDeclared(t *testing.T) {
	js, err := os.ReadFile("../../internal/panel/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"'api_key'", "'listen'"} {
		if !strings.Contains(string(js), "RESTORE_KEEP = new Set(["+want) && !strings.Contains(string(js), "RESTORE_KEEP = new Set(["+want+",") {
			// 宽容匹配：集合元素顺序/换行无所谓，只要常量附近出现该键。
			idx := strings.Index(string(js), "RESTORE_KEEP = new Set([")
			if idx < 0 || !strings.Contains(string(js)[idx:idx+200], want) {
				t.Fatalf("RESTORE_KEEP 缺少 %s", want)
			}
		}
	}
}
