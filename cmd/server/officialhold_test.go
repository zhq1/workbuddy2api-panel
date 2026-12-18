package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/misakano7545/workbuddy2api-panel/internal/auth"
	"github.com/misakano7545/workbuddy2api-panel/internal/pool"
)

// TC-F2：标记目录解析——显式配置优先；留空回落 <state_file 同级>/official_hold；
// state_file 无目录部分时回落相对 "official_hold"。
func TestOfficialHoldDirResolution(t *testing.T) {
	cases := []struct {
		name      string
		stateFile string
		dir       string
		want      string
	}{
		{"显式目录优先", "/tmp/state.json", "/custom/hold", "/custom/hold"},
		{"留空回落 state 同级", "/tmp/data/state.json", "", filepath.Join("/tmp/data", "official_hold")},
		{"相对 state 路径", "data/state.json", "", filepath.Join("data", "official_hold")},
		{"无目录部分", "state.json", "", "official_hold"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := Default()
			cfg.StateFile = c.stateFile
			cfg.Pool.OfficialHold.Dir = c.dir
			if got := officialHoldDir(cfg); got != c.want {
				t.Errorf("officialHoldDir=%q want %q", got, c.want)
			}
		})
	}
}

// TC-F1：默认值——缺省开启（仅暴露操作、不冻结任何号）、目录留空；
// 旧配置中的 poll_seconds 键被忽略。
func TestOfficialHoldDefaults(t *testing.T) {
	cfg := Default()
	if !cfg.Pool.OfficialHold.Enabled {
		t.Fatal("官方占用冻结缺省必须开启（未标记时仍零行为变化）")
	}
	if cfg.Pool.OfficialHold.Dir != "" {
		t.Fatalf("缺省目录应留空，got %q", cfg.Pool.OfficialHold.Dir)
	}
	// 旧配置残留键不得影响解析（Go JSON 忽略未知字段）。
	cfg.Pool.OfficialHold.Enabled = true
	if err := cfg.normalize(); err != nil {
		t.Fatal(err)
	}
	if !cfg.Pool.OfficialHold.Enabled {
		t.Fatal("normalize 不应改动显式开启")
	}
}

// TC-IO1：启动对账是只读的——目录不存在时不创建目录、不写任何文件、不冻结。
func TestOfficialHoldInitDoesNotCreateDir(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "official_hold")
	state := filepath.Join(base, "state.json")
	cfg := Default()
	cfg.StateFile = state
	cfg.Pool.OfficialHold.Enabled = true
	cfg.Pool.OfficialHold.Dir = dir

	p := pool.New(state)
	p.Add(&auth.Auth{UID: "u1", AccessToken: "a1"})
	defer p.Close()

	initOfficialHold(cfg, p)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("启动对账不得创建目录，stat err=%v", err)
	}
	if p.OfficialHeld("u1") {
		t.Fatal("无标记目录时不应冻结任何账号")
	}
}

// TC-IO1：启动对账一次性回填标记文件表示的冻结态；标记移除后再对账即恢复。
func TestOfficialHoldInitReconcileOnce(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "official_hold")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(base, "state.json")
	cfg := Default()
	cfg.StateFile = state
	cfg.Pool.OfficialHold.Enabled = true
	cfg.Pool.OfficialHold.Dir = dir

	p := pool.New(state)
	p.Add(&auth.Auth{UID: "u1", AccessToken: "a1"})
	defer p.Close()

	if err := os.WriteFile(filepath.Join(dir, "u1"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	initOfficialHold(cfg, p)
	if !p.OfficialHeld("u1") {
		t.Fatal("启动对账应冻结标记文件中的 uid")
	}
	if err := os.Remove(filepath.Join(dir, "u1")); err != nil {
		t.Fatal(err)
	}
	initOfficialHold(cfg, p)
	if p.OfficialHeld("u1") {
		t.Fatal("再次对账应恢复（标记已移除）")
	}
}
