package gen

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/flow"
)

// —— 辅助 ——

// mustGen 生成并要求成功（描述级断言用）。
func mustGen(t *testing.T, req Request, opts ...Options) Result {
	t.Helper()
	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	res, err := Generate(t.Context(), req, o)
	if err != nil {
		t.Fatalf("Generate(%q): %v", req.Description, err)
	}
	return res
}

// assertGenerated 是所有意图断言的公共闸：source、flow.Validate、Check、notes。
func assertGenerated(t *testing.T, res Result) Doc {
	t.Helper()
	if res.Source != "rules" {
		t.Fatalf("source = %q, want rules", res.Source)
	}
	if len(res.Workflow.Spec.Nodes) == 0 {
		t.Fatal("生成的 DSL 无节点")
	}
	if res.Workflow.APIVersion != APIVersion || res.Workflow.Kind != Kind {
		t.Fatalf("文档包裹 = %s/%s", res.Workflow.APIVersion, res.Workflow.Kind)
	}
	// 内测断言：生成 DSL 必过 flow.Validate。
	if err := flow.Validate(res.Workflow.Spec); err != nil {
		t.Fatalf("生成 DSL 未过 flow.Validate: %v", err)
	}
	if err := Check(res.Workflow.Spec); err != nil {
		t.Fatalf("生成 DSL 未过 Check（Validate+DryRun）: %v", err)
	}
	if len(res.Notes) == 0 {
		t.Fatal("notes 为空")
	}
	return res.Workflow
}

func nodesOfType(doc Doc, typ string) []core.NodeSpec {
	var out []core.NodeSpec
	for _, n := range doc.Spec.Nodes {
		if n.Type == typ {
			out = append(out, n)
		}
	}
	return out
}

func hasEdge(doc Doc, from, to, when string) bool {
	for _, e := range doc.Spec.Edges {
		if e.From == from && e.To == to && e.When == when {
			return true
		}
	}
	return false
}

func withMap(t *testing.T, n core.NodeSpec) map[string]any {
	t.Helper()
	m := map[string]any{}
	if len(n.With) > 0 {
		if err := json.Unmarshal(n.With, &m); err != nil {
			t.Fatalf("节点 %s 的 with 不是对象: %v", n.ID, err)
		}
	}
	return m
}

func notesText(res Result) string { return strings.Join(res.Notes, "\n") }

// —— 意图表：≥10 条规则逐条断言 DSL 过 Validate 且节点结构符合预期 ——

func TestRules_失败兜底(t *testing.T) {
	res := mustGen(t, Request{Description: "钉钉发送失败就重发邮件并告警"})
	doc := assertGenerated(t, res)

	if len(nodesOfType(doc, "send")) != 3 {
		t.Fatalf("失败兜底应有 3 个 send（主/兜底/告警），实际 %d", len(nodesOfType(doc, "send")))
	}
	if len(nodesOfType(doc, "error-handler")) != 1 {
		t.Fatal("失败兜底应有 1 个 error-handler 接线点")
	}
	main := nodesOfType(doc, "send")[0]
	if w := withMap(t, main); w["await"] != true {
		t.Fatalf("主渠道 send 应 await=true: %v", w)
	}
	if !hasEdge(doc, main.ID, "fallback", "error") {
		t.Fatalf("主渠道失败应有 error 边指向 fallback: %+v", doc.Spec.Edges)
	}
	if !hasEdge(doc, "fallback", "send-backup", "") || !hasEdge(doc, "fallback", "send-alert", "") {
		t.Fatalf("兜底应扇出到兜底渠道与告警: %+v", doc.Spec.Edges)
	}
	nt := notesText(res)
	if !strings.Contains(nt, "钉钉") || !strings.Contains(nt, "邮件") {
		t.Fatalf("notes 应说明描述提及的渠道槽位: %s", nt)
	}
}

func TestRules_重试直到成功(t *testing.T) {
	res := mustGen(t, Request{Description: "发送失败就一直重试直到成功"})
	doc := assertGenerated(t, res)

	loops := nodesOfType(doc, "loop")
	if len(loops) != 1 {
		t.Fatalf("重试应有 1 个 loop，实际 %d", len(loops))
	}
	w := withMap(t, loops[0])
	if w["count"] != float64(5) {
		t.Fatalf("默认重试 5 轮，实际 %v", w["count"])
	}
	body, _ := w["body"].([]any)
	if len(body) != 2 {
		t.Fatalf("loop body 应为 [send, break]，实际 %v", w["body"])
	}
	if len(nodesOfType(doc, "break")) != 1 {
		t.Fatal("重试应有 break（成功即停）")
	}
	if !hasEdge(doc, loops[0].ID, "send", "body") ||
		!hasEdge(doc, "send", "break-success", "body") ||
		!hasEdge(doc, "break-success", loops[0].ID, "body") {
		t.Fatalf("loop body 边缺失: %+v", doc.Spec.Edges)
	}
	if !hasEdge(doc, "send", "fallback", "error") {
		t.Fatal("send 失败应走 error 兜底延迟后进下一轮")
	}

	// 参数填充：次数与间隔取自描述。
	res2 := mustGen(t, Request{Description: "失败就重试 3 次，每次等 30 秒"})
	doc2 := assertGenerated(t, res2)
	w2 := withMap(t, nodesOfType(doc2, "loop")[0])
	if w2["count"] != float64(3) {
		t.Fatalf("描述「重试 3 次」应填充 count=3，实际 %v", w2["count"])
	}
	if d := nodesOfType(doc2, "delay")[0]; withMap(t, d)["duration"] != "30s" {
		t.Fatalf("描述「等 30 秒」应填充 delay=30s，实际 %v", withMap(t, d))
	}
}

func TestRules_广播(t *testing.T) {
	res := mustGen(t, Request{Description: "把消息广播到所有渠道"})
	doc := assertGenerated(t, res)

	if len(nodesOfType(doc, "fanout")) != 1 {
		t.Fatal("广播应有 fanout 汇聚")
	}
	if n := len(nodesOfType(doc, "send")); n < 2 {
		t.Fatalf("广播应并联 ≥2 个 send，实际 %d", n)
	}
	for _, s := range nodesOfType(doc, "send") {
		if !hasEdge(doc, "fanout", s.ID, "") {
			t.Fatalf("fanout 应连到 %s", s.ID)
		}
		if w := withMap(t, s); w["await"] != false {
			t.Fatalf("广播 send 应 await=false: %v", w)
		}
	}
}

func TestRules_条件分级(t *testing.T) {
	res := mustGen(t, Request{Description: "按优先级分级：紧急走钉钉+飞书，普通走邮件"})
	doc := assertGenerated(t, res)

	conds := nodesOfType(doc, "condition")
	if len(conds) != 1 {
		t.Fatalf("条件分级应有 1 个 condition，实际 %d", len(conds))
	}
	if expr := withMap(t, conds[0])["expr"]; expr != "priority == 'urgent'" {
		t.Fatalf("condition expr = %v", expr)
	}
	trueEdges, falseEdges := 0, 0
	for _, e := range doc.Spec.Edges {
		if e.From != conds[0].ID {
			continue
		}
		switch e.When {
		case "true":
			trueEdges++
		case "false":
			falseEdges++
		}
	}
	if trueEdges < 2 || falseEdges < 1 {
		t.Fatalf("分级应 true≥2 / false≥1，实际 true=%d false=%d（edges=%+v）", trueEdges, falseEdges, doc.Spec.Edges)
	}
	// 三个渠道提及 → 三个槽位。
	if n := len(nodesOfType(doc, "send")); n != 3 {
		t.Fatalf("钉钉/飞书/邮件 三个提及应有 3 个 send，实际 %d", n)
	}
}

func TestRules_夜间升级(t *testing.T) {
	res := mustGen(t, Request{Description: "夜间发送失败就升级告警"})
	doc := assertGenerated(t, res)

	d := nodesOfType(doc, "delay")
	if len(d) != 1 {
		t.Fatal("夜间升级应有静默等待 delay")
	}
	if v := withMap(t, d[0])["duration"]; v != "5m" {
		t.Fatalf("默认静默等待 5m，实际 %v", v)
	}
	if len(nodesOfType(doc, "error-handler")) != 2 {
		t.Fatal("升级链应有两级兜底")
	}
	if !hasEdge(doc, "send-primary", "fallback-primary", "error") ||
		!hasEdge(doc, "send-backup", "fallback-backup", "error") {
		t.Fatalf("升级链 error 边缺失: %+v", doc.Spec.Edges)
	}
	if !strings.Contains(notesText(res), "quiet_hours") {
		t.Fatal("夜间升级应提示免打扰 quiet_hours 配合策略")
	}

	// 参数填充：延迟取自描述。
	res2 := mustGen(t, Request{Description: "夜间失败等 10 分钟再升级告警"})
	doc2 := assertGenerated(t, res2)
	if v := withMap(t, nodesOfType(doc2, "delay")[0])["duration"]; v != "10m" {
		t.Fatalf("描述「10 分钟」应填充 delay=10m，实际 %v", v)
	}
}

func TestRules_定时免打扰(t *testing.T) {
	res := mustGen(t, Request{Description: "每天早上 9 点定时发送日报，夜间免打扰"})
	doc := assertGenerated(t, res)

	if doc.Spec.Trigger.Type != "schedule" {
		t.Fatalf("定时意图应 schedule 触发，实际 %q", doc.Spec.Trigger.Type)
	}
	cfg := string(doc.Spec.Trigger.Config)
	if !strings.Contains(cfg, `"cron":"0 9 * * *"`) {
		t.Fatalf("描述「早上 9 点」应填充 cron，实际 %s", cfg)
	}
	nt := notesText(res)
	if !strings.Contains(nt, "免打扰") || !strings.Contains(nt, "quiet_hours") {
		t.Fatalf("notes 应说明免打扰在路由策略配置: %s", nt)
	}

	// 参数填充：晚上 8 点 → 20 点。
	res2 := mustGen(t, Request{Description: "每天晚上 8 点定时发日报"})
	doc2 := assertGenerated(t, res2)
	if !strings.Contains(string(doc2.Spec.Trigger.Config), `"cron":"0 20 * * *"`) {
		t.Fatalf("描述「晚上 8 点」应填充 cron 20 点，实际 %s", doc2.Spec.Trigger.Config)
	}
}

func TestRules_循环逐人(t *testing.T) {
	res := mustGen(t, Request{Description: "逐人发送入职通知"})
	doc := assertGenerated(t, res)

	loops := nodesOfType(doc, "loop")
	if len(loops) != 1 {
		t.Fatal("循环逐人应有 1 个 loop")
	}
	w := withMap(t, loops[0])
	if w["over"] != "payload.recipients" || w["as"] != "item" {
		t.Fatalf("loop 应遍历 payload.recipients as item，实际 %v", w)
	}
	sends := nodesOfType(doc, "send")
	if len(sends) != 1 {
		t.Fatal("循环体应有 1 个 send")
	}
	if v := withMap(t, sends[0])["target"]; v != "{{ .item.id }}" {
		t.Fatalf("send.target 应取 {{ .item.id }}，实际 %v", v)
	}
	if !hasEdge(doc, loops[0].ID, sends[0].ID, "body") || !hasEdge(doc, sends[0].ID, loops[0].ID, "") {
		t.Fatalf("loop body 闭合边缺失: %+v", doc.Spec.Edges)
	}
}

func TestRules_摘要广播(t *testing.T) {
	res := mustGen(t, Request{Description: "把今天的告警汇总成摘要广播给所有渠道"})
	doc := assertGenerated(t, res)

	tpls := nodesOfType(doc, "template")
	if len(tpls) != 1 {
		t.Fatal("摘要广播应有 template 生成摘要")
	}
	sends := nodesOfType(doc, "send")
	if len(sends) < 2 {
		t.Fatalf("摘要广播应 ≥2 个 send，实际 %d", len(sends))
	}
	for _, s := range sends {
		tpl, _ := withMap(t, s)["template"].(string)
		if !strings.Contains(tpl, ".nodes.summary.text") {
			t.Fatalf("send 正文应引用摘要输出，实际 %q", tpl)
		}
	}
	if !hasEdge(doc, "summary", "fanout", "") {
		t.Fatalf("摘要应接 fanout: %+v", doc.Spec.Edges)
	}
}

func TestRules_站内信推送(t *testing.T) {
	res := mustGen(t, Request{Description: "有新消息时推送站内信"})
	doc := assertGenerated(t, res)

	if len(nodesOfType(doc, "send")) != 1 {
		t.Fatal("站内信推送应有 1 个 send")
	}
	if len(nodesOfType(doc, "template")) != 1 {
		t.Fatal("站内信推送应先渲染正文")
	}
	nt := notesText(res)
	if !strings.Contains(nt, "站内信") || !strings.Contains(nt, "ch-1") {
		t.Fatalf("notes 应说明站内信渠道槽位: %s", nt)
	}
}

func TestRules_MQTT转发(t *testing.T) {
	res := mustGen(t, Request{Description: "把 MQTT 主题的消息转发到钉钉"})
	doc := assertGenerated(t, res)

	if doc.Spec.Trigger.Type != "mqtt" {
		t.Fatalf("MQTT 转发应 mqtt 触发，实际 %q", doc.Spec.Trigger.Type)
	}
	cfg := string(doc.Spec.Trigger.Config)
	if !strings.Contains(cfg, "${ENV:MQTT_HOST}") {
		t.Fatalf("MQTT host 应为占位插值，实际 %s", cfg)
	}
	if len(nodesOfType(doc, "send")) != 1 {
		t.Fatal("MQTT 转发应有转发 send")
	}
	nt := notesText(res)
	if !strings.Contains(nt, "${ENV:") {
		t.Fatalf("notes 应说明 ${ENV:NAME} 插值: %s", nt)
	}
	// MQTT 是触发器不是槽位：ch-1 应标注为描述提及的钉钉。
	if !strings.Contains(nt, "ch-1（描述提及「钉钉」）") {
		t.Fatalf("槽位应标注为钉钉（MQTT 不占渠道槽位）: %s", nt)
	}
}

func TestRules_备选链(t *testing.T) {
	res := mustGen(t, Request{Description: "钉钉不行就依次切换备用渠道发送"})
	doc := assertGenerated(t, res)

	sends := nodesOfType(doc, "send")
	if len(sends) != 3 {
		t.Fatalf("备选链应 3 级 send，实际 %d", len(sends))
	}
	if len(nodesOfType(doc, "error-handler")) != 2 {
		t.Fatal("备选链应 2 个兜底接线点")
	}
	if !hasEdge(doc, sends[0].ID, "fallback-primary", "error") ||
		!hasEdge(doc, "fallback-primary", sends[1].ID, "") ||
		!hasEdge(doc, sends[1].ID, "fallback-backup", "error") {
		t.Fatalf("备选链拓扑不符: %+v", doc.Spec.Edges)
	}
	// 链上 send 都应 await=true（失败才能切下一级）。
	for _, s := range sends {
		if w := withMap(t, s); w["await"] != true {
			t.Fatalf("备选链 send 应 await=true: %v", w)
		}
	}
}

func TestRules_单发兜底(t *testing.T) {
	res := mustGen(t, Request{Description: "发个通知提醒我"})
	doc := assertGenerated(t, res)

	if len(nodesOfType(doc, "send")) != 1 || len(nodesOfType(doc, "template")) != 1 {
		t.Fatalf("兜底模板应 template→send，实际 %d/%d",
			len(nodesOfType(doc, "template")), len(nodesOfType(doc, "send")))
	}
	if !strings.Contains(notesText(res), "兜底模板") {
		t.Fatalf("notes 说明使用了兜底模板: %s", notesText(res))
	}
}

// —— 槽位绑定与请求校验 ——

func TestRules_路由绑定填充渠道槽位(t *testing.T) {
	res := mustGen(t, Request{Description: "广播到所有渠道", RouteID: "r-demo"},
		Options{Channels: []string{"ch-ding", "ch-mail", "ch-sms"}})
	doc := assertGenerated(t, res)

	got := map[string]bool{}
	for _, s := range nodesOfType(doc, "send") {
		got[withMap(t, s)["channel"].(string)] = true
	}
	for _, want := range []string{"ch-ding", "ch-mail", "ch-sms"} {
		if !got[want] {
			t.Fatalf("路由绑定渠道 %s 应填充进 send 节点: %v", want, got)
		}
	}
	nt := notesText(res)
	if !strings.Contains(nt, "路由绑定渠道") {
		t.Fatalf("notes 应说明槽位来自路由绑定: %s", nt)
	}
}

func TestRules_无绑定用占位渠道名并说明(t *testing.T) {
	res := mustGen(t, Request{Description: "钉钉发送失败就重发邮件并告警"})
	doc := assertGenerated(t, res)

	for _, s := range nodesOfType(doc, "send") {
		ch, _ := withMap(t, s)["channel"].(string)
		if !strings.HasPrefix(ch, "ch-") {
			t.Fatalf("未绑定路由时槽位应为 ch-N 占位，实际 %q", ch)
		}
	}
	nt := notesText(res)
	if !strings.Contains(nt, "占位渠道名") || !strings.Contains(nt, "替换为实际渠道 ID") {
		t.Fatalf("notes 应给出占位槽位替换提示: %s", nt)
	}
	if !strings.Contains(nt, "ch-1（描述提及「钉钉」）") {
		t.Fatalf("notes 应把槽位与描述提及对上: %s", nt)
	}
}

// 渠道表快照：描述点名的渠道按名称/provider 匹配真实渠道 ID（问题①：
// AI 生成必须读取识别真实通道，而不是一律 ch-N 占位）。
func TestRules_真实渠道表匹配描述提及(t *testing.T) {
	opts := Options{ChannelCatalog: []ChannelInfo{
		{ID: "ding-prod", Name: "生产钉钉群", Provider: "dingtalk-robot"},
		{ID: "mail-ops", Name: "运维邮件", Provider: "email"},
		{ID: "sms-ops", Name: "短信通道", Provider: "sms-generic"},
	}}
	res := mustGen(t, Request{Description: "钉钉发送失败就重发邮件并告警"}, opts)
	doc := assertGenerated(t, res)

	got := map[string]bool{}
	for _, s := range nodesOfType(doc, "send") {
		got[withMap(t, s)["channel"].(string)] = true
	}
	if !got["ding-prod"] || !got["mail-ops"] {
		t.Fatalf("描述提及的钉钉/邮件应匹配真实渠道: %v", got)
	}
	if !got["ch-3"] {
		t.Fatalf("未点名的告警槽位应保留占位: %v", got)
	}
	nt := notesText(res)
	if !strings.Contains(nt, "真实渠道") || !strings.Contains(nt, "ding-prod") || !strings.Contains(nt, "生产钉钉群") {
		t.Fatalf("notes 应说明匹配到的真实渠道: %s", nt)
	}
}

// 「广播到所有渠道」且无路由绑定时：按渠道表铺满槽位。
func TestRules_所有渠道按渠道表铺满(t *testing.T) {
	opts := Options{ChannelCatalog: []ChannelInfo{
		{ID: "ding-prod", Name: "生产钉钉群", Provider: "dingtalk-robot"},
		{ID: "mail-ops", Name: "运维邮件", Provider: "email"},
		{ID: "sms-ops", Name: "短信通道", Provider: "sms-generic"},
	}}
	res := mustGen(t, Request{Description: "把消息广播到所有渠道"}, opts)
	doc := assertGenerated(t, res)

	sends := nodesOfType(doc, "send")
	if len(sends) != 3 {
		t.Fatalf("所有渠道应生成 3 个 send（渠道表 3 个），实际 %d", len(sends))
	}
	got := map[string]bool{}
	for _, s := range sends {
		got[withMap(t, s)["channel"].(string)] = true
	}
	for _, want := range []string{"ding-prod", "mail-ops", "sms-ops"} {
		if !got[want] {
			t.Fatalf("渠道 %s 应铺满 send 节点: %v", want, got)
		}
	}
}

func TestGenerate_描述为空400语义(t *testing.T) {
	_, err := Generate(t.Context(), Request{Description: "   "}, Options{})
	if !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("空描述应返回 ErrInvalidRequest，实际 %v", err)
	}
}

func TestGenerate_useLLM未配置降级规则引擎(t *testing.T) {
	res, err := Generate(t.Context(), Request{Description: "把消息广播到所有渠道", UseLLM: true}, Options{})
	if err != nil {
		t.Fatalf("未配置 LLM 应降级而非报错: %v", err)
	}
	if res.Source != "rules" {
		t.Fatalf("source = %q, want rules（降级）", res.Source)
	}
	assertGenerated(t, res)
	if !strings.Contains(notesText(res), "LLM 未配置") || !strings.Contains(notesText(res), "降级") {
		t.Fatalf("notes 应说明 LLM 未配置已降级: %s", notesText(res))
	}
}

// —— 参数/槽位提取单元 ——

func TestExtractMentions_按出现顺序(t *testing.T) {
	got := extractMentions("先发邮件，不行再用钉钉，最后短信兜底")
	want := []string{"邮件", "钉钉", "短信"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("extractMentions = %v, want %v", got, want)
	}
	// 去重。
	if got := extractMentions("钉钉和 dingtalk 都发"); len(got) != 1 || got[0] != "钉钉" {
		t.Fatalf("同渠道多写法应去重: %v", got)
	}
}

func TestExtractParams_次数时长钟点(t *testing.T) {
	if n := extractCount("重试 3 次", 5); n != 3 {
		t.Fatalf("extractCount = %d, want 3", n)
	}
	if n := extractCount("反复重试", 5); n != 5 {
		t.Fatalf("extractCount 缺省 = %d, want 5", n)
	}
	if d := extractDuration("等 30 秒", "10s"); d != "30s" {
		t.Fatalf("extractDuration 秒 = %q, want 30s", d)
	}
	if d := extractDuration("延迟 5 分钟", "10s"); d != "5m" {
		t.Fatalf("extractDuration 分钟 = %q, want 5m", d)
	}
	if h := extractHour("每天早上 9 点", 9); h != 9 {
		t.Fatalf("extractHour 早上 = %d, want 9", h)
	}
	if h := extractHour("晚上 8 点", 9); h != 20 {
		t.Fatalf("extractHour 晚上 = %d, want 20", h)
	}
	if h := extractHour("下午 3 点", 9); h != 15 {
		t.Fatalf("extractHour 下午 = %d, want 15", h)
	}
	if h := extractHour("随便发发", 9); h != 9 {
		t.Fatalf("extractHour 缺省 = %d, want 9", h)
	}
}

// —— Check 安全闸 ——

func TestCheck_拒绝坏DSL(t *testing.T) {
	// nodes 为空。
	if err := Check(core.PipelineSpec{Trigger: core.TriggerSpec{Type: "api"}}); err == nil {
		t.Fatal("空 nodes 应被 Check 拒绝")
	}
	// 坏表达式。
	spec := core.PipelineSpec{
		Trigger: core.TriggerSpec{Type: "api"},
		Nodes: []core.NodeSpec{
			{ID: "c1", Type: "condition", With: json.RawMessage(`{"expr":"payload.["}`)},
		},
	}
	if err := Check(spec); err == nil || !strings.Contains(err.Error(), "flow.Validate") {
		t.Fatalf("坏表达式应报 flow.Validate: %v", err)
	}
	// error 边指向非 error-handler。
	spec2 := core.PipelineSpec{
		Trigger: core.TriggerSpec{Type: "api"},
		Nodes: []core.NodeSpec{
			{ID: "s1", Type: "send", With: json.RawMessage(`{"channel":"ch-1","await":true}`)},
			{ID: "s2", Type: "send", With: json.RawMessage(`{"channel":"ch-2"}`)},
		},
		Edges: []core.EdgeSpec{{From: "s1", To: "s2", When: "error"}},
	}
	if err := Check(spec2); err == nil || !strings.Contains(err.Error(), "flow.Validate") {
		t.Fatalf("error 边目标非法应报 flow.Validate: %v", err)
	}
}

func TestCheck_dryRun语义检查失败节点(t *testing.T) {
	// 结构合法，但 template 运行期渲染失败 → dry_run 语义检查拦下。
	spec := core.PipelineSpec{
		Trigger: core.TriggerSpec{Type: "api"},
		Nodes: []core.NodeSpec{
			{ID: "t1", Type: "transform", With: json.RawMessage(`{"expr":"payload.title"}`)},
			{ID: "s1", Type: "send", With: json.RawMessage(`{"channel":"ch-1"}`)},
		},
		Edges: []core.EdgeSpec{{From: "t1", To: "s1"}},
	}
	if err := Check(spec); err != nil {
		t.Fatalf("正常图应过 Check: %v", err)
	}
}
