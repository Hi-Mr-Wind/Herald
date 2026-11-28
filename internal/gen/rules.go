package gen

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/hi-mr-wind/herald/internal/core"
)

// 本地规则引擎：意图表（关键词/模式匹配）→ 预设模板 + 参数填充。
//
// 零依赖、确定性、秒出；模板与 web/src/lib/presets.ts 同源形状（同构的节点图），
// 槽位语义一致：渠道从路由绑定取，缺位用占位名 ch-N（notes 说明每个槽位）。
// 每条产出都过 Check（flow.Validate + dry_run 语义检查）。

// —— 生成中的图（构件与 web/src/lib/strategyToWorkflow.ts Graph 同形）——

type graph struct {
	nodes  []core.NodeSpec
	edges  []core.EdgeSpec
	limits core.LimitsSpec
	used   map[string]bool
}

func newGraph() *graph { return &graph{used: map[string]bool{}} }

// add 追加节点（id 冲突时自动 -2/-3 去重，返回实际落图节点）；with 可省略。
func (g *graph) add(id, typ, name string, with ...map[string]any) core.NodeSpec {
	base := id
	for n := 2; g.used[id]; n++ {
		id = fmt.Sprintf("%s-%d", base, n)
	}
	g.used[id] = true
	n := core.NodeSpec{ID: id, Type: typ, Name: name}
	if len(with) > 0 && len(with[0]) > 0 {
		b, err := json.Marshal(with[0])
		if err == nil {
			n.With = b
		}
	}
	g.nodes = append(g.nodes, n)
	return n
}

// edge 追加一条边（when 为空即无标签出边）。
func (g *graph) edge(from, to, when string) {
	e := core.EdgeSpec{From: from, To: to}
	if when != "" {
		e.When = when
	}
	g.edges = append(g.edges, e)
}

// —— 槽位与参数填充 ——

// bctx 是一次规则构建的上下文。
type bctx struct {
	desc       string
	slots      []string      // 渠道槽位内容（路由绑定 channel_ids；空 → 占位 ch-N）
	mentions   []string      // 描述提及的渠道名（按出现顺序，对应槽位）
	mentionCh  []string      // 与 mentions 对齐：匹配到的真实渠道 ID（""=渠道表无匹配）
	catalog    []ChannelInfo // 已启用渠道表快照（规则按名称/provider 匹配）
	notes      []string      // 构建期补充的规则特有提示
	maxSlot    int           // 用到的最大槽位下标（-1 = 未用）
	allCatalog bool          // 「所有渠道」意图：无提及/绑定时按渠道表顺序铺满槽位
}

func newBCtx(desc string, slots []string, catalog []ChannelInfo) *bctx {
	c := &bctx{desc: desc, slots: slots, catalog: catalog, maxSlot: -1}
	c.mentions = extractMentions(desc)
	c.mentionCh = make([]string, len(c.mentions))
	// 描述点名的渠道 → 渠道表里的真实渠道 ID（路由绑定优先，已绑定时不再匹配）。
	if len(c.slots) == 0 {
		used := make(map[string]bool, len(catalog))
		for i, m := range c.mentions {
			if ch, ok := matchChannel(m, catalog, used); ok {
				c.mentionCh[i] = ch.ID
				used[ch.ID] = true
			}
		}
	}
	return c
}

// catalogFill 判定槽位是否可按渠道表顺序自动铺满（仅「所有渠道」语义且
// 描述未点名、路由未绑定时启用，避免给单发意图随便挑一个渠道）。
func (c *bctx) catalogFill() bool {
	return c.allCatalog && len(c.mentions) == 0 && len(c.slots) == 0 && len(c.catalog) > 0
}

// ch 取第 i 个渠道槽位，优先级：路由绑定 id → 描述提及匹配的真实渠道 →
// 「所有渠道」按渠道表顺序 → 占位名 ch-N。
func (c *bctx) ch(i int) string {
	if i > c.maxSlot {
		c.maxSlot = i
	}
	if i < len(c.slots) {
		if s := strings.TrimSpace(c.slots[i]); s != "" {
			return s
		}
	}
	if i < len(c.mentionCh) && c.mentionCh[i] != "" {
		return c.mentionCh[i]
	}
	if c.catalogFill() && i < len(c.catalog) {
		return c.catalog[i].ID
	}
	return fmt.Sprintf("ch-%d", i+1)
}

// sendSlots 计算 send 槽位数：路由绑定 / 描述提及 / 渠道表（所有渠道）/ 下限取大。
func (c *bctx) sendSlots(min int) int {
	n := len(c.slots)
	if len(c.mentions) > n {
		n = len(c.mentions)
	}
	if c.catalogFill() && len(c.catalog) > n {
		n = len(c.catalog)
	}
	if n < min {
		n = min
	}
	return n
}

// channelLexicon 是渠道关键词词典（提取顺序即槽位顺序）。
var channelLexicon = []struct {
	label string
	words []string
}{
	{"钉钉", []string{"钉钉", "dingtalk"}},
	{"飞书", []string{"飞书", "lark"}},
	{"邮件", []string{"邮件", "邮箱", "email", "mail", "smtp"}},
	{"短信", []string{"短信", "sms"}},
	{"企业微信", []string{"企业微信", "wecom"}},
	{"Telegram", []string{"telegram"}},
	{"Discord", []string{"discord"}},
	{"Webhook", []string{"webhook"}},
	{"站内信", []string{"站内信"}},
	{"MQTT", []string{"mqtt"}},
}

// extractMentions 提取描述中提及的渠道名（按首次出现顺序，去重）。
func extractMentions(desc string) []string {
	lower := strings.ToLower(desc)
	type hit struct {
		at    int
		label string
	}
	var hits []hit
	for _, e := range channelLexicon {
		best := -1
		for _, w := range e.words {
			if i := strings.Index(lower, strings.ToLower(w)); i >= 0 && (best < 0 || i < best) {
				best = i
			}
		}
		if best >= 0 {
			hits = append(hits, hit{best, e.label})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].at < hits[j].at })
	out := make([]string, 0, len(hits))
	seen := map[string]bool{}
	for _, h := range hits {
		if seen[h.label] {
			continue
		}
		seen[h.label] = true
		out = append(out, h.label)
	}
	return out
}

// channelAliases 返回某渠道标签的全部别名（含 provider 常见写法）。
func channelAliases(label string) []string {
	for _, e := range channelLexicon {
		if e.label == label {
			return e.words
		}
	}
	return nil
}

// matchChannel 在渠道表里为描述提及的渠道标签找真实渠道：按渠道名 / provider /
// id 做不区分大小写的子串匹配，跳过已占用渠道。找不到返回 false（保留占位）。
func matchChannel(mention string, catalog []ChannelInfo, used map[string]bool) (ChannelInfo, bool) {
	words := channelAliases(mention)
	if len(words) == 0 || len(catalog) == 0 {
		return ChannelInfo{}, false
	}
	for _, c := range catalog {
		if used[c.ID] {
			continue
		}
		hay := strings.ToLower(c.ID + " " + c.Name + " " + c.Provider)
		for _, w := range words {
			if strings.Contains(hay, strings.ToLower(w)) {
				return c, true
			}
		}
	}
	return ChannelInfo{}, false
}

var (
	countRe = regexp.MustCompile(`(\d+)\s*次`)
	durRe   = regexp.MustCompile(`(\d+)\s*(小时|分钟|秒钟|秒|h|m|s)`)
	hourRe  = regexp.MustCompile(`(早上|上午|中午|下午|晚上|凌晨)?\s*(\d{1,2})\s*[点时]`)
)

// extractCount 提取描述里的次数（"重试 3 次"）；无/非法回退 def。
func extractCount(desc string, def int) int {
	if m := countRe.FindStringSubmatch(desc); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 && n <= 1000 {
			return n
		}
	}
	return def
}

// extractDuration 提取描述里的时长（"等 10 秒 / 延迟 5 分钟 / 3 小时"）为 Go duration；
// 无/非法回退 def。
func extractDuration(desc, def string) string {
	m := durRe.FindStringSubmatch(desc)
	if m == nil {
		return def
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n <= 0 || n > 1000 {
		return def
	}
	unit := map[string]string{"小时": "h", "分钟": "m", "秒钟": "s", "秒": "s", "h": "h", "m": "m", "s": "s"}[m[2]]
	if unit == "" {
		return def
	}
	return strconv.Itoa(n) + unit
}

// extractHour 提取描述里的钟点（"早上 9 点 / 晚上 8 点"）；下午/晚上 +12；
// 无/非法回退 def。
func extractHour(desc string, def int) int {
	m := hourRe.FindStringSubmatch(desc)
	if m == nil {
		return def
	}
	h, err := strconv.Atoi(m[2])
	if err != nil || h > 24 {
		return def
	}
	switch m[1] {
	case "下午", "晚上":
		if h < 12 {
			h += 12
		}
	case "中午":
		h = 12
	case "凌晨":
		if h == 12 {
			h = 0
		}
	default: // 早上/上午/无修饰：24 点制原样
		if h == 24 {
			h = 0
		}
	}
	if h < 0 || h > 23 {
		return def
	}
	return h
}

// —— 构件（与 web/src/lib/presets.ts 同源形状）——

// mkSend 组装 send 节点 with（channel/await + 可选 target/template）。
func mkSend(ch string, await bool, extra map[string]any) map[string]any {
	w := map[string]any{"channel": ch, "await": await}
	for k, v := range extra {
		w[k] = v
	}
	return w
}

// buildBroadcast 广播：N≥2 经 fanout 汇聚并联 send（await:false）。
func buildBroadcast(c *bctx) Doc {
	g := newGraph()
	c.allCatalog = true // 「所有渠道」：无点名/绑定时按渠道表铺满
	n := c.sendSlots(2)
	hub := g.add("fanout", "fanout", "并联")
	sends := make([]core.NodeSpec, 0, n)
	for i := 0; i < n; i++ {
		sends = append(sends, g.add(fmt.Sprintf("send-%d", i+1), "send", fmt.Sprintf("发送 %d", i+1),
			mkSend(c.ch(i), false, nil)))
	}
	for _, s := range sends {
		g.edge(hub.ID, s.ID, "")
	}
	return wrapDoc("广播", core.TriggerSpec{Type: "api"}, *g)
}

// buildFailoverChain 备选链：send1(await) --error--> 兜底 --> send2(await)…链尾失败=run 失败。
func buildFailoverChain(c *bctx) Doc {
	g := newGraph()
	chain := []string{c.ch(0), c.ch(1), c.ch(2)}
	var prevFallback *core.NodeSpec
	for i, ch := range chain {
		s := g.add(fmt.Sprintf("send-%s", []string{"primary", "backup", "tertiary"}[i]), "send",
			[]string{"主渠道发送", "备用发送", "第三渠道发送"}[i], mkSend(ch, true, nil))
		if prevFallback != nil {
			g.edge(prevFallback.ID, s.ID, "")
		}
		if i < len(chain)-1 {
			fb := g.add(fmt.Sprintf("fallback-%s", []string{"primary", "backup"}[i]), "error-handler", "兜底")
			g.edge(s.ID, fb.ID, "error")
			prevFallback = &fb
		}
	}
	return wrapDoc("备选链", core.TriggerSpec{Type: "api"}, *g)
}

// buildFallbackDemo 失败兜底链：主发(await)失败 → 兜底接线点 → 换渠道再发 + 失败告警。
func buildFallbackDemo(c *bctx) Doc {
	g := newGraph()
	main := g.add("send-main", "send", "主渠道发送", mkSend(c.ch(0), true, nil))
	catchPoint := g.add("fallback", "error-handler", "失败兜底")
	backup := g.add("send-backup", "send", "兜底渠道", mkSend(c.ch(1), false, nil))
	alert := g.add("send-alert", "send", "失败告警", mkSend(c.ch(2), false, nil))
	g.edge(main.ID, catchPoint.ID, "error")
	g.edge(catchPoint.ID, backup.ID, "")
	g.edge(catchPoint.ID, alert.ID, "")
	c.notes = append(c.notes,
		"error-handler 是「接线点」：把失败上下文（error/failed_node）交给下游节点补救；兜底跑完 run 照常成功")
	return wrapDoc("失败兜底链", core.TriggerSpec{Type: "api"}, *g)
}

// buildRetryUntilSuccess 重试直到成功：loop N 轮 { send(await) → 成功即 break | 失败兜底延迟进下一轮 }。
func buildRetryUntilSuccess(c *bctx) Doc {
	g := newGraph()
	tries := extractCount(c.desc, 5)
	delayDur := extractDuration(c.desc, "10s")
	send := g.add("send", "send", "尝试发送", mkSend(c.ch(0), true, nil))
	br := g.add("break-success", "break", "成功即停", map[string]any{"expr": fmt.Sprintf("nodes.%s != nil", send.ID)})
	loop := g.add("retry-loop", "loop", "重试循环", map[string]any{
		"count": tries, "body": []string{send.ID, br.ID}, "maxIterations": 0,
	})
	eh := g.add("fallback", "error-handler", "失败兜底")
	delay := g.add("retry-delay", "delay", "等一会再试", map[string]any{"duration": delayDur})
	g.edge(loop.ID, send.ID, "body")
	g.edge(send.ID, br.ID, "body")
	g.edge(br.ID, loop.ID, "body")
	g.edge(send.ID, eh.ID, "error")
	g.edge(eh.ID, delay.ID, "")
	g.edge(delay.ID, loop.ID, "")
	c.notes = append(c.notes,
		"break 的条件 nodes.<send> != nil = 发送上一步有输出即成功即停；每轮含引擎自带的投递重试")
	return wrapDoc("重试直到成功", core.TriggerSpec{Type: "api"}, *g)
}

// buildConditionalTiers 条件分级：priority=='urgent' → 高优并联 ×2；否则常规渠道。
func buildConditionalTiers(c *bctx) Doc {
	g := newGraph()
	total := c.sendSlots(3)
	cond := g.add("cond-urgent", "condition", "紧急优先级", map[string]any{"expr": "priority == 'urgent'"})
	for i := 0; i < 2; i++ {
		s := g.add(fmt.Sprintf("send-hi-%d", i+1), "send", fmt.Sprintf("高优发送 %d", i+1), mkSend(c.ch(i), false, nil))
		g.edge(cond.ID, s.ID, "true")
	}
	for i := 2; i < total; i++ {
		s := g.add(fmt.Sprintf("send-std-%d", i-1), "send", fmt.Sprintf("常规发送 %d", i-1), mkSend(c.ch(i), false, nil))
		g.edge(cond.ID, s.ID, "false")
	}
	c.notes = append(c.notes,
		"条件表达式 priority == 'urgent' 取自请求优先级（环境：payload/variables/params/priority/target/nodes），可按需修改")
	return wrapDoc("条件分级", core.TriggerSpec{Type: "api"}, *g)
}

// buildNightEscalation 夜间静默升级链：主发失败 → 静默等待 → 备用发 → 仍失败 → 兜底告警。
func buildNightEscalation(c *bctx) Doc {
	g := newGraph()
	delayDur := extractDuration(c.desc, "5m")
	primary := g.add("send-primary", "send", "主渠道发送", mkSend(c.ch(0), true, nil))
	fb1 := g.add("fallback-primary", "error-handler", "兜底")
	delay := g.add("delay-retry", "delay", "静默等待", map[string]any{"duration": delayDur})
	backup := g.add("send-backup", "send", "备用发送", mkSend(c.ch(1), true, nil))
	fb2 := g.add("fallback-backup", "error-handler", "兜底")
	alert := g.add("send-alert", "send", "兜底告警", mkSend(c.ch(2), false, nil))
	g.edge(primary.ID, fb1.ID, "error")
	g.edge(fb1.ID, delay.ID, "")
	g.edge(delay.ID, backup.ID, "")
	g.edge(backup.ID, fb2.ID, "error")
	g.edge(fb2.ID, alert.ID, "")
	c.notes = append(c.notes,
		"夜间逻辑建议配合路由策略的免打扰（quiet_hours）；表达式环境无 hour 变量，此处用延迟升级链表达静默重试")
	return wrapDoc("夜间静默升级链", core.TriggerSpec{Type: "api"}, *g)
}

// buildScheduleQuiet 定时 + 免打扰：schedule 触发（cron 参数填充）→ 渲染正文 → 发送。
// 免打扰（quiet_hours）是路由策略级配置（policy-spec），DSL 不表达。
func buildScheduleQuiet(c *bctx) Doc {
	g := newGraph()
	hour := extractHour(c.desc, 9)
	tpl := g.add("tpl", "template", "渲染正文", map[string]any{
		"template": "【定时通知】{{ .payload.title }}\n{{ .payload.detail }}",
	})
	send := g.add("send", "send", "定时发送", mkSend(c.ch(0), false, nil))
	g.edge(tpl.ID, send.ID, "")
	c.notes = append(c.notes,
		fmt.Sprintf("trigger.type=schedule：config.cron 已按描述填为 \"0 %d * * *\"（每天 %d 点），可按需调整", hour, hour),
		"免打扰（quiet_hours）是路由策略级配置（policy-spec），不在工作流 DSL 表达 —— 请在路由策略里配置")
	return wrapDoc("定时+免打扰", core.TriggerSpec{
		Type:   "schedule",
		Config: json.RawMessage(fmt.Sprintf(`{"cron":"0 %d * * *"}`, hour)),
	}, *g)
}

// buildLoopPerRecipient 循环逐人：loop(payload.recipients) --body--> send(target={{ .item.id }})。
func buildLoopPerRecipient(c *bctx) Doc {
	g := newGraph()
	send := g.add("send-recipient", "send", "逐人发送", mkSend(c.ch(0), false, map[string]any{
		"target": "{{ .item.id }}",
	}))
	loop := g.add("loop-1", "loop", "逐人循环", map[string]any{
		"over": "payload.recipients", "as": "item", "maxIterations": 0, "body": []string{send.ID},
	})
	g.edge(loop.ID, send.ID, "body")
	g.edge(send.ID, loop.ID, "") // body 末节点回连所属 loop（无标签）
	c.notes = append(c.notes,
		"send.target 以 {{ .item.id }} 取当前收件人；引擎当前将 target 原样投递（模板渲染待引擎支持），固定接收方可直接填 ID")
	return wrapDoc("循环逐人", core.TriggerSpec{Type: "api"}, *g)
}

// buildSummaryFanout 摘要广播：template（生成摘要文本）→ fanout → 并联 send（正文引用摘要输出）。
func buildSummaryFanout(c *bctx) Doc {
	g := newGraph()
	c.allCatalog = true // 「摘要广播到所有渠道」：无点名/绑定时按渠道表铺满
	summary := g.add("summary", "template", "生成摘要", map[string]any{
		"template": "摘要：{{ .payload.title }}\n级别：{{ .priority }}\n{{ .payload.detail }}",
	})
	n := c.sendSlots(2)
	sends := make([]core.NodeSpec, 0, n)
	for i := 0; i < n; i++ {
		sends = append(sends, g.add(fmt.Sprintf("send-%d", i+1), "send", fmt.Sprintf("发送 %d", i+1),
			mkSend(c.ch(i), false, map[string]any{"template": fmt.Sprintf("{{ .nodes.%s.text }}", summary.ID)})))
	}
	if len(sends) > 1 {
		hub := g.add("fanout", "fanout", "并联")
		g.edge(summary.ID, hub.ID, "")
		for _, s := range sends {
			g.edge(hub.ID, s.ID, "")
		}
	} else {
		g.edge(summary.ID, sends[0].ID, "")
	}
	return wrapDoc("摘要广播", core.TriggerSpec{Type: "api"}, *g)
}

// buildInAppPush 站内信推送：渲染站内信正文 → 发送站内信渠道。
func buildInAppPush(c *bctx) Doc {
	g := newGraph()
	tpl := g.add("tpl", "template", "渲染站内信正文", map[string]any{
		"template": "【站内信】{{ .payload.title }}\n{{ .payload.detail }}",
	})
	send := g.add("send-inapp", "send", "站内信推送", mkSend(c.ch(0), false, nil))
	g.edge(tpl.ID, send.ID, "")
	c.notes = append(c.notes,
		"站内信渠道请替换为实际 provider 渠道（如 hosted 站内信渠道），target 留空=发给路由绑定目标")
	return wrapDoc("站内信推送", core.TriggerSpec{Type: "api"}, *g)
}

// buildMQTTForward MQTT 转发：mqtt 触发器（占位订阅配置）→ 渲染正文 → 发送到渠道。
func buildMQTTForward(c *bctx) Doc {
	// MQTT 在此意图里是触发器而非渠道槽位：从槽位标注里剔除，避免 ch-1 错标成 MQTT。
	kept := c.mentions[:0]
	for _, m := range c.mentions {
		if m != "MQTT" {
			kept = append(kept, m)
		}
	}
	c.mentions = kept
	g := newGraph()
	tpl := g.add("tpl", "template", "渲染转发正文", map[string]any{
		"template": "{{ default .payload.message .payload.text }}",
	})
	send := g.add("send", "send", "转发到渠道", mkSend(c.ch(0), false, nil))
	g.edge(tpl.ID, send.ID, "")
	c.notes = append(c.notes,
		"trigger.type=mqtt：host/topic 为占位（支持 ${ENV:NAME} 插值，如 ${ENV:MQTT_HOST}），请替换为实际 broker 与主题；QoS1=至少一次")
	return wrapDoc("MQTT 转发", core.TriggerSpec{
		Type:   "mqtt",
		Config: json.RawMessage(`{"host":"${ENV:MQTT_HOST}","topic":"sensors/#","qos":0}`),
	}, *g)
}

// buildSingleSend 单发（兜底默认）：渲染正文 → 单渠道发送。
func buildSingleSend(c *bctx) Doc {
	g := newGraph()
	tpl := g.add("tpl", "template", "渲染正文", map[string]any{
		"template": "{{ default .payload.message .payload.title }}",
	})
	send := g.add("send", "send", "发送", mkSend(c.ch(0), false, nil))
	g.edge(tpl.ID, send.ID, "")
	c.notes = append(c.notes,
		"未识别出明确的多节点意图（如兜底/重试/广播/分级），已生成单发模板；可在此基础上继续编辑或换用预设库")
	return wrapDoc("单发", core.TriggerSpec{Type: "api"}, *g)
}

// —— 意图表（≥10 条规则，具体者优先；得分相同时先列者胜）——

// rule 是一条意图规则：关键词组匹配打分 + 预设模板构建。
type rule struct {
	key  string
	name string
	// must 每组至少一个关键词命中才匹配（大小写不敏感）。
	must [][]string
	// want 命中加分，用于规则间排序（更具体者胜出）。
	want [][]string
	// fallback 为兜底规则（无关键词；其余规则都不命中时启用）。
	fallback bool
	build    func(c *bctx) Doc
}

func matchWords(lower string, group []string) bool {
	for _, w := range group {
		if strings.Contains(lower, strings.ToLower(w)) {
			return true
		}
	}
	return false
}

// score 返回规则得分（0 = 不匹配）。
func (r rule) score(lower string) int {
	if r.fallback {
		return 0
	}
	for _, g := range r.must {
		if !matchWords(lower, g) {
			return 0
		}
	}
	s := 1
	for _, g := range r.want {
		if matchWords(lower, g) {
			s++
		}
	}
	return s
}

// matchedWords 返回命中的关键词（每个命中组取首个命中词，生成依据用）。
func (r rule) matchedWords(lower string) []string {
	var out []string
	for _, g := range append(append([][]string{}, r.must...), r.want...) {
		for _, w := range g {
			if strings.Contains(lower, strings.ToLower(w)) {
				out = append(out, w)
				break
			}
		}
	}
	return out
}

// rules 是意图表：顺序 = 同分时的优先级（具体意图在前，兜底在最后）。
var rules = []rule{
	{
		key: "mqtt-forward", name: "MQTT 转发",
		must:  [][]string{{"mqtt", "broker", "订阅主题"}},
		want:  [][]string{{"转发", "发送", "通知", "推送"}},
		build: buildMQTTForward,
	},
	{
		key: "inapp-push", name: "站内信推送",
		must:  [][]string{{"站内信", "应用内", "in-app", "站内"}},
		want:  [][]string{{"推送", "发送", "通知", "新消息"}},
		build: buildInAppPush,
	},
	{
		key: "schedule-quiet", name: "定时+免打扰",
		must:  [][]string{{"定时", "每天", "每周", "每月", "早上", "上午", "下午", "晚上", "日报", "周报", "月报", "cron", "定期", "准时"}},
		want:  [][]string{{"免打扰", "勿扰", "静音", "quiet"}, {"点", "时", "cron"}},
		build: buildScheduleQuiet,
	},
	{
		key: "loop-recipient", name: "循环逐人",
		must:  [][]string{{"逐人", "每人", "逐个", "挨个", "每位", "一个个", "逐条"}},
		want:  [][]string{{"发送", "通知", "推送", "发", "投递"}},
		build: buildLoopPerRecipient,
	},
	{
		key: "summary-fanout", name: "摘要广播",
		must:  [][]string{{"摘要", "汇总", "总结", "概要", "digest"}},
		want:  [][]string{{"广播", "发送", "推送", "通知", "群发", "每个渠道", "所有渠道"}},
		build: buildSummaryFanout,
	},
	{
		key: "conditional-tiers", name: "条件分级",
		must:  [][]string{{"紧急", "优先级", "分级", "urgent", "priority", "等级", "p0", "p1", "严重", "高优"}},
		want:  [][]string{{"高优", "普通", "常规", "渠道", "发送", "通知", "不同", "分别"}},
		build: buildConditionalTiers,
	},
	{
		key: "night-escalation", name: "夜间升级",
		must:  [][]string{{"夜间", "晚上", "夜里", "深夜", "凌晨", "静默"}},
		want:  [][]string{{"升级", "告警", "报警", "重发", "备用", "失败", "重试", "延迟"}},
		build: buildNightEscalation,
	},
	{
		key: "retry-until-success", name: "重试直到成功",
		must:  [][]string{{"重试", "再试", "尝试", "重发几次", "试几次"}},
		want:  [][]string{{"直到成功", "成功为止", "为止", "反复", "一直", "不断", "不停", "为止", "次"}},
		build: buildRetryUntilSuccess,
	},
	{
		key: "failover-chain", name: "备选链",
		must:  [][]string{{"备选", "备用", "failover", "依次", "顺序", "切换", "降级", "轮换", "换着"}},
		want:  [][]string{{"失败", "错误", "成功", "渠道", "不行", "不可用"}},
		build: buildFailoverChain,
	},
	{
		key: "broadcast", name: "广播",
		must:  [][]string{{"广播", "群发", "所有渠道", "全部渠道", "每个渠道", "多渠道", "同时发"}},
		want:  [][]string{{"全部", "所有", "每个", "并联", "一起"}},
		build: buildBroadcast,
	},
	{
		key: "fallback-catch", name: "失败兜底",
		must:  [][]string{{"失败", "出错", "错误", "不成功", "发不出"}},
		want:  [][]string{{"兜底", "重发", "补发", "告警", "报警", "通知管理员", "备用", "换渠道", "邮件"}},
		build: buildFallbackDemo,
	},
	{
		key:  "single-send",
		name: "单发",
		// 兜底默认：其余规则都不命中时启用。
		fallback: true,
		build:    buildSingleSend,
	},
}

// generateRules 是规则引擎入口：意图匹配 → 模板构建 → Check → notes。
func generateRules(desc string, opts Options) (Result, error) {
	catalog := opts.channelCatalog()
	emit(opts, "step", "parse", "解析描述与渠道线索", fmt.Sprintf("渠道表：%d 个已启用渠道", len(catalog)))
	lower := strings.ToLower(desc)
	best, bestScore := -1, 0
	for i, r := range rules {
		if s := r.score(lower); s > bestScore {
			bestScore, best = s, i
		}
	}
	if best < 0 {
		for i, r := range rules {
			if r.fallback {
				best = i
				break
			}
		}
	}
	if best < 0 {
		return Result{}, fmt.Errorf("%w: 意图表缺兜底规则", ErrInvalidRequest)
	}
	r := rules[best]
	if r.fallback {
		emit(opts, "step", "intent", fmt.Sprintf("未命中具体意图，使用兜底模板「%s」", r.name), "")
	} else {
		kw := r.matchedWords(lower)
		emit(opts, "step", "intent", fmt.Sprintf("命中意图规则「%s」", r.name), strings.Join(kw, "、"))
	}
	c := newBCtx(desc, opts.Channels, catalog)
	doc := r.build(c)
	emit(opts, "step", "build", "已生成节点图",
		fmt.Sprintf("%d 个节点 / %d 条边", len(doc.Spec.Nodes), len(doc.Spec.Edges)))
	emit(opts, "step", "validate", "执行结构校验与样例干跑", "flow.Validate + dry_run")
	if err := Check(doc.Spec); err != nil {
		emit(opts, "error", "check", "生成结果未通过校验", err.Error())
		return Result{}, fmt.Errorf("规则 %q 生成的工作流未通过校验: %w", r.key, err)
	}
	emit(opts, "validate", "check", "校验通过：结构合法、样例干跑无失败节点", "")

	notes := make([]string, 0, 8)
	if r.fallback {
		notes = append(notes, fmt.Sprintf("生成依据：未命中具体意图规则，使用兜底模板「%s」", r.name))
	} else if ws := r.matchedWords(lower); len(ws) > 0 {
		notes = append(notes, fmt.Sprintf("生成依据：命中意图规则「%s」（关键词：%s）", r.name, strings.Join(ws, "、")))
	} else {
		notes = append(notes, fmt.Sprintf("生成依据：命中意图规则「%s」", r.name))
	}
	notes = append(notes, c.notes...)
	notes = append(notes, slotNotes(c, opts)...)
	emit(opts, "step", "done", "生成完成",
		fmt.Sprintf("来源：本地规则引擎（%s）", r.name))
	return Result{Source: "rules", Workflow: doc, Notes: notes}, nil
}

// slotNotes 生成渠道槽位说明：路由绑定 / 描述提及匹配到的真实渠道 / 占位名。
func slotNotes(c *bctx, opts Options) []string {
	if c.maxSlot < 0 {
		return nil
	}
	out := make([]string, 0, c.maxSlot+2)
	unmatched := make([]string, 0, len(c.mentions))
	for i := 0; i <= c.maxSlot; i++ {
		slot := fmt.Sprintf("ch-%d", i+1)
		label := ""
		if i < len(c.mentions) {
			label = fmt.Sprintf("（描述提及「%s」）", c.mentions[i])
		}
		if i < len(opts.Channels) && strings.TrimSpace(opts.Channels[i]) != "" {
			out = append(out, fmt.Sprintf("渠道槽位 %s%s = 路由绑定渠道 %q，已填充进 send 节点", slot, label, opts.Channels[i]))
			continue
		}
		if i < len(c.mentionCh) && c.mentionCh[i] != "" {
			if ch, ok := channelByID(c.catalog, c.mentionCh[i]); ok {
				out = append(out, fmt.Sprintf("渠道槽位 %s%s = 真实渠道 %q（%s，provider %s），已填充进 send 节点",
					slot, label, ch.ID, ch.Name, ch.Provider))
			} else {
				out = append(out, fmt.Sprintf("渠道槽位 %s%s = 真实渠道 %q，已填充进 send 节点", slot, label, c.mentionCh[i]))
			}
			continue
		}
		if c.catalogFill() && i < len(c.catalog) {
			ch := c.catalog[i]
			out = append(out, fmt.Sprintf("渠道槽位 %s = 真实渠道 %q（%s，provider %s）：描述未点名，按渠道表顺序填充，可在画布替换",
				slot, ch.ID, ch.Name, ch.Provider))
			continue
		}
		if i < len(c.mentions) {
			unmatched = append(unmatched, c.mentions[i])
			out = append(out, fmt.Sprintf("渠道槽位 %s%s 未在渠道表找到匹配的真实渠道，是占位渠道名，请在 send 节点替换为实际渠道 ID", slot, label))
		} else {
			out = append(out, fmt.Sprintf("渠道槽位 %s 是占位渠道名，请在 send 节点替换为实际渠道 ID", slot))
		}
	}
	if len(c.catalog) > 0 && len(unmatched) > 0 {
		out = append(out, fmt.Sprintf("渠道表当前有 %d 个已启用渠道，但没有匹配「%s」的渠道；可先在「渠道」页创建对应渠道",
			len(c.catalog), strings.Join(unmatched, "、")))
	}
	if len(c.catalog) == 0 {
		out = append(out, "未读取到已启用渠道（渠道表为空），send 节点只能先用占位名 ch-N")
	}
	return out
}

// channelByID 在渠道表里按 id 查条目。
func channelByID(catalog []ChannelInfo, id string) (ChannelInfo, bool) {
	for _, c := range catalog {
		if c.ID == id {
			return c, true
		}
	}
	return ChannelInfo{}, false
}
