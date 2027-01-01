package main

import "testing"

func TestIsChannelUnconfiguredReason(t *testing.T) {
	yes := []string{
		"通知渠道未匹配或未启用",
		"通知渠道未注册",
		"通知渠道未注册: telegram",
		"没有匹配的可发送通知渠道（目标渠道未启用或未勾选对应消息分类开关）",
	}
	for _, s := range yes {
		if !isChannelUnconfiguredReason(s) {
			t.Fatalf("应识别为通知渠道未配置: %q", s)
		}
	}
	no := []string{"", "网关异常", "请求超时", "Web 消息存储未配置"}
	for _, s := range no {
		if isChannelUnconfiguredReason(s) {
			t.Fatalf("不应识别为通知渠道未配置: %q", s)
		}
	}
}
