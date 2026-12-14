package server

// web AI 对话的私有联网开关 web_search:true 的测试。
// 覆盖矩阵：WS-01 无字段零开销；WS-02 false 不发；WS-03 true 触发探测+检索+注入；
// WS-04 私有字段不透传上游；WS-05 检索失败降级普通对话；WS-06 既有 /v1/messages 不受影响。

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// WS-01/02：字段缺失或非 true 时 body 原样返回，不打任何上游。
func TestChatWebSearchOffIsNoop(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"字段缺失", `{"model":"m","messages":[{"role":"user","content":"hi"}]}`},
		{"字段为false", `{"model":"m","web_search":false,"messages":[{"role":"user","content":"hi"}]}`},
		{"字段为字符串", `{"model":"m","web_search":"true","messages":[{"role":"user","content":"hi"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &searchToolFake{}
			h := newSearchToolHandler(f)
			got := string(h.augmentChatWebSearch(context.Background(), []byte(tc.body)))
			if got != tc.body {
				t.Errorf("无效应原样返回：\ngot  %s\nwant %s", got, tc.body)
			}
			if f.chatCalls != 0 || len(f.searchQ) != 0 {
				t.Errorf("不应打上游：chat=%d search=%d", f.chatCalls, len(f.searchQ))
			}
		})
	}
}

// WS-03/04：字段为 true → 探测（模型写检索词）→ 检索 → 结果注入，且私有字段被剥离。
func TestChatWebSearchOnAugmentsAndStripsField(t *testing.T) {
	f := &searchToolFake{}
	h := newSearchToolHandler(f)
	body := []byte(`{"model":"m","web_search":true,"messages":[{"role":"user","content":"电梯维保新规"}]}`)
	got := h.augmentChatWebSearch(context.Background(), body)

	// 私有字段必须消失（上游不认识它）。
	var final map[string]any
	if err := json.Unmarshal(got, &final); err != nil {
		t.Fatalf("增强后 body 非法 JSON: %v / %s", err, got)
	}
	if _, has := final[chatWebSearchField]; has {
		t.Fatalf("私有联网字段未剥离，会透传上游: %s", got)
	}
	// 探测轮打了上游，检索词来自模型而非用户原话。
	if f.chatCalls < 2 {
		t.Fatalf("探测轮应至少 2 次，实际 %d", f.chatCalls)
	}
	if len(f.searchQ) != 1 || f.searchQ[0] != "玉林 电梯 维保" {
		t.Fatalf("检索词应来自模型探测，实际 %v", f.searchQ)
	}
	// 结果注入到最终 body 的 messages 尾部，且带 URL。
	last := lastMessage(final)
	if !strings.Contains(last, "联网检索结果") || !strings.Contains(last, "http://scjdglj.gxzf.example/1.shtml") {
		t.Fatalf("最终 body 未注入联网结果: %s", last)
	}
}

// WS-05：检索失败 → 降级为普通对话（body 仍在，但无联网结果），私有字段仍剥离。
func TestChatWebSearchDegradesOnSearchFailure(t *testing.T) {
	f := &searchToolFake{searchFail: true}
	h := newSearchToolHandler(f)
	body := []byte(`{"model":"m","web_search":true,"messages":[{"role":"user","content":"hi"}]}`)
	got := h.augmentChatWebSearch(context.Background(), body)
	if string(got) == string(body) {
		t.Error("失败时也应剥离私有字段（body 应与原不同）")
	}
	var obj map[string]any
	_ = json.Unmarshal(got, &obj)
	if _, has := obj[chatWebSearchField]; has {
		t.Fatalf("失败降级时私有字段仍未剥离: %s", got)
	}
	// searchAugment 既有语义：失败时也注入一句「检索失败」如实告诉模型，
	// 但不能带成功结果 URL、也不能静默当成「网上没有」。
	last := lastMessage(obj)
	if !strings.Contains(last, "失败") {
		t.Errorf("检索失败应如实告知模型: %s", got)
	}
	if strings.Contains(last, "http://") {
		t.Errorf("检索失败不应带成功结果 URL: %s", got)
	}
}

// WS-06：端到端 /v1/chat/completions 带 web_search:true → 200 正常流，字段不泄漏到上游。
func TestChatCompletionsWebSearchEndToEnd(t *testing.T) {
	f := &searchToolFake{}
	h := newSearchToolHandler(f)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(
		`{"model":"m","web_search":true,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)))
	if rec.Code != 200 {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "data: [DONE]") {
		t.Fatalf("非正常 SSE 流: %s", rec.Body.String())
	}
	for i, b := range f.chatBodies {
		var obj map[string]any
		if json.Unmarshal([]byte(b), &obj) != nil {
			continue
		}
		if _, has := obj[chatWebSearchField]; has {
			t.Errorf("第 %d 次上游请求顶层泄漏了私有联网字段: %s", i+1, b)
		}
	}
}
