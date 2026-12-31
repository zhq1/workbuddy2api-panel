package reqlog

import "testing"

// TestPruneCadence 归档清理与日志 flush 解耦：flush 仍每秒，prune 每 30 秒一次。
// 旧实现两个动作挂在同一个 1s ticker 上，归档文件一多就每秒扫目录+stat。
func TestPruneCadence(t *testing.T) {
	every := archivePruneEvery
	if every != 30 {
		t.Fatalf("清理节拍 = %d，期望 30s", every)
	}
	for i := 1; i < archivePruneEvery; i++ {
		due, next := pruneDue(every)
		if due {
			t.Fatalf("第 %d 秒不应清理", i)
		}
		every = next
	}
	if every != 1 {
		t.Fatalf("第 %d 秒后计数应为 1，实际 %d", archivePruneEvery-1, every)
	}
	due, next := pruneDue(every)
	if !due || next != archivePruneEvery {
		t.Fatalf("第 %d 秒应清理并重置计数，due=%v next=%d", archivePruneEvery, due, next)
	}
}
