package panel

import (
	"strings"
	"testing"
)

// TestAutoTaskLogLine 覆盖矩阵：panel: task auto 日志必须带 msg（失败原因），
// 且保留既有字段（uid/code/status/progress/claimed/claim_error）。
// 六要素：编号 / 场景 / 输入 / 预期 / 实际 / 覆盖目标。
func TestAutoTaskLogLine(t *testing.T) {
	long := strings.Repeat("x", 250)
	cases := []struct {
		id, scene string
		uid, code string
		out       autoTaskOutcome
		wants     []string
		cover     string
	}{
		{
			id: "L1", scene: "error 带失败原因（本次缺陷场景：查询任务失败）",
			uid: "dbad7c0327a34071a22d132b5ea7cddf", code: "chat_5",
			out:   autoTaskOutcome{Status: "error", Message: "查询任务失败: 上游返回 401"},
			wants: []string{"panel: task auto", "status=error", `claim_error=""`, `msg="查询任务失败: 上游返回 401"`},
			cover: "错误态日志必须暴露 msg",
		},
		{
			id: "L2", scene: "done 成功态带动作说明",
			uid: "u1", code: "Sequential_Tasks_6",
			out:   autoTaskOutcome{Status: "done", Message: "已自动领奖 +10 分 +5 能", ProgressBefore: "10/10", ProgressAfter: "10/10", Claimed: true},
			wants: []string{"status=done", "progress=10/10->10/10", "claimed=true", `msg="已自动领奖 +10 分 +5 能"`},
			cover: "成功态字段不回归",
		},
		{
			id: "L3", scene: "awaiting_progress 异步计分未达标",
			uid: "u2", code: "RichMeow_Chat",
			out:   autoTaskOutcome{Status: "awaiting_progress", Message: "服务端进度尚未达标", ProgressBefore: "0/1", ProgressAfter: "0/1"},
			wants: []string{"status=awaiting_progress", "progress=0/1->0/1", "claimed=false", `msg="服务端进度尚未达标"`},
			cover: "等待态日志",
		},
		{
			id: "L4", scene: "claim_pending 领奖失败保留 claim_error 与 msg",
			uid: "u3", code: "first_buddy",
			out:   autoTaskOutcome{Status: "claim_pending", Message: "任务已达标，但领奖失败: 429", ClaimError: "429 Too Many Requests"},
			wants: []string{"status=claim_pending", `claim_error="429 Too Many Requests"`, `msg="任务已达标，但领奖失败: 429"`},
			cover: "领奖失败双字段",
		},
		{
			id: "L5", scene: "skipped 无自动动作",
			uid: "u4", code: "unknown",
			out:   autoTaskOutcome{Status: "skipped", Message: "未配置该任务的自动动作"},
			wants: []string{"status=skipped", `msg="未配置该任务的自动动作"`},
			cover: "跳过态日志",
		},
		{
			id: "L6", scene: "空 msg 不产生非法格式（仍输出 msg=\"\"）",
			uid: "u5", code: "c",
			out:   autoTaskOutcome{Status: "error"},
			wants: []string{"panel: task auto uid=u5 code=c status=error", `msg=""`},
			cover: "空值边界",
		},
		{
			id: "L7", scene: "超长 msg 截断到 200 字节上限",
			uid: "u6", code: "c",
			out:   autoTaskOutcome{Status: "error", Message: long},
			wants: []string{"status=error", `msg="` + truncateStr(long, 200) + `"`},
			cover: "超长文本",
		},
		{
			id: "L8", scene: "uid/code 缺失（defer 早期 a==nil / act==nil）",
			uid: "?", code: "?",
			out:   autoTaskOutcome{Status: "error", Message: "账号凭证不可用"},
			wants: []string{"uid=? code=? status=error", `msg="账号凭证不可用"`},
			cover: "空账号/空动作边界",
		},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			got := autoTaskLogLine(tc.uid, tc.code, tc.out)
			if strings.Contains(got, "\n") {
				t.Errorf("%s(%s) 实际: 日志含换行; 预期: 单行", tc.id, tc.scene)
			}
			for _, w := range tc.wants {
				if !strings.Contains(got, w) {
					t.Errorf("%s(%s) 输入=%+v 预期包含=%q 实际=%q 覆盖目标=%s", tc.id, tc.scene, tc.out, w, got, tc.cover)
				}
			}
			// L7 截断上限校验：不得输出完整 250 字。
			if tc.id == "L7" && strings.Contains(got, long) {
				t.Errorf("%s(%s) 预期: msg 截断至 200; 实际: 完整 250 字未截断", tc.id, tc.scene)
			}
		})
	}
}
