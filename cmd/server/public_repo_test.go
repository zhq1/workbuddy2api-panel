package main

import "testing"

// 自动升级源必须指向本 fork 的公开仓库，不得指上游：
// 上游 Releases 与本 fork 二进制不兼容，误指会把旧功能覆盖掉。
func TestAppRepositoryPointsToThisFork(t *testing.T) {
	const want = "zhq1/workbuddy2api-panel"
	if appRepository != want {
		t.Fatalf("appRepository=%q want %q", appRepository, want)
	}
	if appRepository == "misakano7545/workbuddy2api-panel" {
		t.Fatal("禁止保留上游作为自动升级源")
	}
}
