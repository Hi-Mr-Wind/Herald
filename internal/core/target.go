package core

import (
	"encoding/json"
	"strings"
)

// DefaultTargetKey 是渠道配置里的平台级可选键：消息未带 targets 时的缺省接收方。
// 插件不感知该键（docs/api.md「渠道 config」）：引擎入队与渠道试发都按它兜底，
// 因此"渠道 = 一个固定接收方"的用法不必让业务侧关心收件人。
const DefaultTargetKey = "default_target"

// ResolveTarget 解析一条投递的接收方：消息级 targets 优先（取首个非空 ID），
// 否则回落到渠道配置的 default_target；都没有时返回空串。
// 引擎入队（OutboxRecord.Target）与渠道试发共用此语义，避免两处行为漂移。
func ResolveTarget(targets []Target, cfg json.RawMessage) string {
	if len(targets) > 0 && targets[0].ID != "" {
		return targets[0].ID
	}
	return DefaultTargetFromConfig(cfg)
}

// DefaultTargetFromConfig 只读渠道配置的 default_target（缺省接收方）。
// 配置缺失/非法/非字符串/空白都返回空串——试发与入队都不应因配置形状报错。
func DefaultTargetFromConfig(cfg json.RawMessage) string {
	if len(cfg) == 0 {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(cfg, &m); err != nil {
		return ""
	}
	s, _ := m[DefaultTargetKey].(string)
	return strings.TrimSpace(s)
}
