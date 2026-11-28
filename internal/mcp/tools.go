package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
)

// idPattern 与管理面校验一致（internal/api/admin.go）：小写字母开头，可含数字与连字符。
var idPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,63}$`)

// toolDef 是一个 MCP 工具：名称、描述（含危险性说明）、参数 JSON Schema、执行体。
// run 的返回值序列化为工具结果明文（pretty JSON）；返回 error 时以 isError+明文透传。
type toolDef struct {
	name        string
	description string
	schema      json.RawMessage
	run         func(ctx context.Context, c *Client, args json.RawMessage) (any, error)
}

// decodeArgs 解析工具入参（空入参视作 {}）。
func decodeArgs(raw json.RawMessage, v any) error {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("参数不是合法 JSON: %w", err)
	}
	return nil
}

// checkID 校验资源 id 格式（与管理面一致）。
func checkID(id string) error {
	if id == "" {
		return errors.New("id 必填")
	}
	if !idPattern.MatchString(id) {
		return errors.New("id 必须匹配 ^[a-z][a-z0-9-]{1,63}$（与管理面一致）")
	}
	return nil
}

// raw 是嵌入结果的 JSON 原文占位（保持透传不改写）。
type raw = json.RawMessage

// —— 工具入参结构 ——

type routeGetArgs struct {
	ID string `json:"id"`
}

type messageListArgs struct {
	Status  string `json:"status,omitempty"`
	RouteID string `json:"route_id,omitempty"`
	Limit   int    `json:"limit,omitempty"`
	Offset  int    `json:"offset,omitempty"`
}

type messageGetArgs struct {
	ID string `json:"id"`
}

type runListArgs struct {
	RouteID string `json:"route_id"`
}

type runGetArgs struct {
	ID string `json:"id"`
}

type pluginGetConfigArgs struct {
	ID string `json:"id"`
}

type metricsSummaryArgs struct {
	Window string `json:"window,omitempty"`
}

type limitArgs struct {
	Limit int `json:"limit,omitempty"`
}

type notifyTarget struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type notifyAttachment struct {
	Type string `json:"type"`
	URL  string `json:"url"`
	Name string `json:"name,omitempty"`
	MIME string `json:"mime,omitempty"`
	Size int64  `json:"size,omitempty"`
}

type notifyArgs struct {
	RouteID        string             `json:"route_id"`
	Payload        json.RawMessage    `json:"payload"`
	IdempotencyKey string             `json:"idempotency_key,omitempty"`
	Format         string             `json:"format,omitempty"`
	Metadata       map[string]string  `json:"metadata,omitempty"`
	Attachments    []notifyAttachment `json:"attachments,omitempty"`
	Params         json.RawMessage    `json:"params,omitempty"`
	Targets        []notifyTarget     `json:"targets,omitempty"`
	Priority       string             `json:"priority,omitempty"`
	TTL            string             `json:"ttl,omitempty"`
	ScheduleAt     string             `json:"schedule_at,omitempty"`
	DryRun         *bool              `json:"dry_run,omitempty"`
}

type routeApplyArgs struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	ChannelIDs []string        `json:"channel_ids"`
	Strategy   json.RawMessage `json:"strategy,omitempty"`
	Workflow   json.RawMessage `json:"workflow,omitempty"`
	Enabled    *bool           `json:"enabled,omitempty"`
	DryRun     *bool           `json:"dry_run,omitempty"`
}

type channelApplyArgs struct {
	ID         string          `json:"id"`
	ProviderID string          `json:"provider_id"`
	Name       string          `json:"name"`
	Config     json.RawMessage `json:"config"`
	Enabled    *bool           `json:"enabled,omitempty"`
	DryRun     *bool           `json:"dry_run,omitempty"`
}

type channelTestArgs struct {
	ID      string         `json:"id"`
	Target  string         `json:"target,omitempty"`
	Payload map[string]any `json:"payload,omitempty"`
}

type pluginInstallArgs struct {
	URL      string `json:"url"`
	PluginID string `json:"plugin_id,omitempty"`
}

type messageReplayArgs struct {
	ID string `json:"id"`
}

// —— 读工具 ——

func toolRouteList(ctx context.Context, c *Client, _ json.RawMessage) (any, error) {
	return c.get(ctx, "/v1/admin/routes", nil)
}

func toolRouteGet(ctx context.Context, c *Client, args json.RawMessage) (any, error) {
	var a routeGetArgs
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if err := checkID(a.ID); err != nil {
		return nil, err
	}
	return c.get(ctx, "/v1/admin/routes/"+url.PathEscape(a.ID), nil)
}

func toolChannelList(ctx context.Context, c *Client, _ json.RawMessage) (any, error) {
	return c.get(ctx, "/v1/admin/channels", nil)
}

// toolChannelGet 合并渠道详情与健康度（GET /v1/admin/channels/{id} + .../health）。
func toolChannelGet(ctx context.Context, c *Client, args json.RawMessage) (any, error) {
	var a routeGetArgs
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if err := checkID(a.ID); err != nil {
		return nil, err
	}
	id := url.PathEscape(a.ID)
	ch, err := c.get(ctx, "/v1/admin/channels/"+id, nil)
	if err != nil {
		return nil, err
	}
	health, err := c.get(ctx, "/v1/admin/channels/"+id+"/health", nil)
	if err != nil {
		return nil, err
	}
	return map[string]any{"channel": raw(ch), "health": raw(health)}, nil
}

func toolMessageList(ctx context.Context, c *Client, args json.RawMessage) (any, error) {
	var a messageListArgs
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	q := url.Values{}
	if a.Status != "" {
		q.Set("status", a.Status)
	}
	if a.RouteID != "" {
		q.Set("route_id", a.RouteID)
	}
	if a.Limit > 0 {
		q.Set("limit", strconv.Itoa(a.Limit))
	}
	if a.Offset > 0 {
		q.Set("offset", strconv.Itoa(a.Offset))
	}
	return c.get(ctx, "/v1/admin/messages", q)
}

func toolMessageGet(ctx context.Context, c *Client, args json.RawMessage) (any, error) {
	var a messageGetArgs
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if a.ID == "" {
		return nil, errors.New("id 必填")
	}
	return c.get(ctx, "/v1/messages/"+url.PathEscape(a.ID), nil)
}

func toolRunList(ctx context.Context, c *Client, args json.RawMessage) (any, error) {
	var a runListArgs
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if err := checkID(a.RouteID); err != nil {
		return nil, fmt.Errorf("route_id: %w", err)
	}
	return c.get(ctx, "/v1/admin/routes/"+url.PathEscape(a.RouteID)+"/runs", nil)
}

func toolRunGet(ctx context.Context, c *Client, args json.RawMessage) (any, error) {
	var a runGetArgs
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if a.ID == "" {
		return nil, errors.New("id 必填")
	}
	return c.get(ctx, "/v1/admin/runs/"+url.PathEscape(a.ID), nil)
}

func toolPluginList(ctx context.Context, c *Client, _ json.RawMessage) (any, error) {
	return c.get(ctx, "/v1/admin/plugins", nil)
}

// toolPluginGetConfig 按 id 取插件配置模型（config_schema）。
// 管理面没有单插件 GET 端点，薄适配为 GET /v1/admin/plugins 后按 id 过滤。
func toolPluginGetConfig(ctx context.Context, c *Client, args json.RawMessage) (any, error) {
	var a pluginGetConfigArgs
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if a.ID == "" {
		return nil, errors.New("id 必填")
	}
	list, err := c.get(ctx, "/v1/admin/plugins", nil)
	if err != nil {
		return nil, err
	}
	var plugins []struct {
		ID           string          `json:"id"`
		Name         string          `json:"name"`
		Version      string          `json:"version"`
		ConfigSchema json.RawMessage `json:"config_schema"`
	}
	if err := json.Unmarshal(list, &plugins); err != nil {
		return nil, fmt.Errorf("解析插件列表失败: %w", err)
	}
	for _, p := range plugins {
		if p.ID == a.ID {
			var schema any
			if len(p.ConfigSchema) > 0 {
				schema = raw(p.ConfigSchema)
			}
			return map[string]any{
				"id":            p.ID,
				"name":          p.Name,
				"version":       p.Version,
				"config_schema": schema,
			}, nil
		}
	}
	return nil, fmt.Errorf("插件 %s 不存在", a.ID)
}

func toolMetricsSummary(ctx context.Context, c *Client, args json.RawMessage) (any, error) {
	var a metricsSummaryArgs
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	q := url.Values{}
	if a.Window != "" {
		q.Set("window", a.Window)
	}
	return c.get(ctx, "/v1/admin/metrics/summary", q)
}

func toolLogQuery(ctx context.Context, c *Client, args json.RawMessage) (any, error) {
	var a limitArgs
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	q := url.Values{}
	if a.Limit > 0 {
		q.Set("limit", strconv.Itoa(a.Limit))
	}
	return c.get(ctx, "/v1/admin/logs", q)
}

func toolAuditList(ctx context.Context, c *Client, args json.RawMessage) (any, error) {
	var a limitArgs
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	q := url.Values{}
	if a.Limit > 0 {
		q.Set("limit", strconv.Itoa(a.Limit))
	}
	return c.get(ctx, "/v1/admin/audit", q)
}

// —— 写工具 ——

// toolNotifySend 发送通知。安全缺省：dry_run 缺省 true——只调 POST /v1/notify {dry_run:true}
// 返回预览（零写入）；显式 dry_run=false 才真实发送，且内嵌 dry_run 先行：
// 先预检（validate→dry_run）通过后再 apply，预检失败即中止不发送。
func toolNotifySend(ctx context.Context, c *Client, args json.RawMessage) (any, error) {
	var a notifyArgs
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if a.RouteID == "" {
		return nil, errors.New("route_id 必填")
	}
	if len(a.Payload) == 0 {
		return nil, errors.New("payload 必填（结构化对象，可为空对象 {}）")
	}
	if a.ScheduleAt != "" {
		if _, err := parseRFC3339(a.ScheduleAt); err != nil {
			return nil, errors.New("schedule_at 不是合法的 RFC3339 时间（如 2026-12-01T10:00:00Z）")
		}
	}
	body := map[string]any{
		"route_id": a.RouteID,
		"payload":  raw(a.Payload),
	}
	if a.IdempotencyKey != "" {
		body["idempotency_key"] = a.IdempotencyKey
	}
	if a.Format != "" {
		body["format"] = a.Format
	}
	if len(a.Metadata) > 0 {
		body["metadata"] = a.Metadata
	}
	if len(a.Attachments) > 0 {
		body["attachments"] = a.Attachments
	}
	if len(a.Params) > 0 {
		body["params"] = raw(a.Params)
	}
	if len(a.Targets) > 0 {
		body["targets"] = a.Targets
	}
	if a.Priority != "" {
		body["priority"] = a.Priority
	}
	if a.TTL != "" {
		body["ttl"] = a.TTL
	}
	if a.ScheduleAt != "" {
		body["schedule_at"] = a.ScheduleAt
	}

	dryRun := true
	if a.DryRun != nil {
		dryRun = *a.DryRun
	}

	// dry_run=true（缺省）：只预览，零写入。
	body["dry_run"] = true
	previewResp, err := c.post(ctx, "/v1/notify", body)
	if err != nil {
		return nil, err
	}
	preview := extractPreview(previewResp)
	if dryRun {
		return map[string]any{
			"changed":  false,
			"dry_run":  true,
			"summary":  "dry_run 预览完成，未发送。确认无误后以 dry_run=false 调用本工具真实发送（不可撤销）。",
			"preview":  raw(preview),
			"api_call": "POST /v1/notify {dry_run:true}",
		}, nil
	}

	// dry_run=false：内嵌 dry_run 先行（validate→dry_run）已通过，apply 真实发送。
	body["dry_run"] = false
	resp, err := c.post(ctx, "/v1/notify", body)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"changed":  true,
		"summary":  "通知已提交发送（不可撤销）",
		"result":   raw(resp),
		"api_call": "POST /v1/notify {dry_run:false}",
	}, nil
}

// extractPreview 取 dry_run 响应中的 preview 字段（没有则用整个响应）。
func extractPreview(resp json.RawMessage) json.RawMessage {
	var body struct {
		Preview json.RawMessage `json:"preview"`
	}
	if err := json.Unmarshal(resp, &body); err == nil && len(body.Preview) > 0 {
		return body.Preview
	}
	return resp
}

// toolRouteApply 创建/更新路由（validate → dry_run → apply）：
//  1. validate：workflow 非空先调 POST /v1/admin/workflow/validate（400 原文透传）；
//  2. dry_run：GET 现状，计算变更预览（action=create/update、diff 摘要）；
//  3. apply：POST /v1/admin/routes（新建）或 PUT /v1/admin/routes/{id}（更新）。
//
// dry_run=true 时只做 1+2 并返回预览，不落库。
func toolRouteApply(ctx context.Context, c *Client, args json.RawMessage) (any, error) {
	var a routeApplyArgs
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if err := checkID(a.ID); err != nil {
		return nil, err
	}
	if a.Name == "" {
		return nil, errors.New("name 必填")
	}
	if len(a.ChannelIDs) == 0 && len(a.Workflow) == 0 {
		return nil, errors.New("channel_ids 不能为空（或提供 workflow）")
	}

	// ① validate：workflow 非空先经管理面校验（错误原文透传，不写入）。
	if len(a.Workflow) > 0 {
		if _, err := c.post(ctx, "/v1/admin/workflow/validate", map[string]any{"workflow": raw(a.Workflow)}); err != nil {
			return nil, err
		}
	}

	// ② dry_run：读取现状，产出变更预览。
	path := "/v1/admin/routes/" + url.PathEscape(a.ID)
	existing, err := c.get(ctx, path, nil)
	created := false
	if err != nil {
		if ae := apiErrorAs(err); ae == nil || ae.Status != http.StatusNotFound {
			return nil, err
		}
		created = true // 不存在 → 将新建
	}
	enabled := true
	if !created {
		var cur struct {
			Enabled bool `json:"enabled"`
		}
		_ = json.Unmarshal(existing, &cur)
		enabled = cur.Enabled
	}
	if a.Enabled != nil {
		enabled = *a.Enabled
	}
	action := "update"
	if created {
		action = "create"
	}
	preview := map[string]any{
		"action":       action,
		"id":           a.ID,
		"name":         a.Name,
		"channel_ids":  a.ChannelIDs,
		"has_workflow": len(a.Workflow) > 0,
		"enabled":      enabled,
	}
	if !created {
		preview["before"] = raw(existing)
	}
	if len(a.Strategy) > 0 {
		preview["strategy"] = raw(a.Strategy)
	}
	dryRun := a.DryRun != nil && *a.DryRun
	if dryRun {
		return map[string]any{
			"changed": false,
			"dry_run": true,
			"summary": "校验通过，变更预览如下（未写入）",
			"preview": preview,
		}, nil
	}

	// ③ apply。
	body := map[string]any{
		"id":          a.ID,
		"name":        a.Name,
		"channel_ids": a.ChannelIDs,
	}
	if len(a.Strategy) > 0 {
		body["strategy"] = raw(a.Strategy)
	}
	if len(a.Workflow) > 0 {
		body["workflow"] = raw(a.Workflow)
	}
	// enabled 恒显式给出：未指定时保留现状（避免更新把已禁用路由悄悄启用），新建缺省 true。
	body["enabled"] = enabled
	var resp json.RawMessage
	summary := "路由已更新: " + a.ID
	if created {
		resp, err = c.post(ctx, "/v1/admin/routes", body)
		summary = "路由已创建: " + a.ID
	} else {
		resp, err = c.put(ctx, path, body)
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"changed":  true,
		"summary":  summary,
		"created":  created,
		"result":   raw(resp),
		"api_call": restCall(created, "/v1/admin/routes", a.ID),
	}, nil
}

func restCall(created bool, base, id string) string {
	if created {
		return "POST " + base
	}
	return "PUT " + base + "/" + id
}

// toolChannelApply 创建/更新渠道（validate → dry_run → apply）：
//  1. validate：本地字段校验（id/插件/名称），config 过插件 schema 由管理面把关；
//  2. dry_run：GET 现状产出变更预览；
//  3. apply：POST /v1/admin/channels 或 PUT /v1/admin/channels/{id}。
//
// dry_run=true 时只做 1+2 并返回预览，不落库。
func toolChannelApply(ctx context.Context, c *Client, args json.RawMessage) (any, error) {
	var a channelApplyArgs
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if err := checkID(a.ID); err != nil {
		return nil, err
	}
	if a.ProviderID == "" {
		return nil, errors.New("provider_id 必填")
	}
	if a.Name == "" {
		return nil, errors.New("name 必填")
	}
	if len(a.Config) == 0 {
		return nil, errors.New("config 必填（渠道配置对象，可为空对象 {}，由插件 schema 校验）")
	}

	path := "/v1/admin/channels/" + url.PathEscape(a.ID)
	existing, err := c.get(ctx, path, nil)
	created := false
	if err != nil {
		if ae := apiErrorAs(err); ae == nil || ae.Status != http.StatusNotFound {
			return nil, err
		}
		created = true
	}
	enabled := true
	if !created {
		var cur struct {
			Enabled bool `json:"enabled"`
		}
		_ = json.Unmarshal(existing, &cur)
		enabled = cur.Enabled
	}
	if a.Enabled != nil {
		enabled = *a.Enabled
	}
	action := "update"
	if created {
		action = "create"
	}
	preview := map[string]any{
		"action":      action,
		"id":          a.ID,
		"provider_id": a.ProviderID,
		"name":        a.Name,
		"enabled":     enabled,
	}
	if !created {
		preview["before"] = raw(existing)
	}
	dryRun := a.DryRun != nil && *a.DryRun
	if dryRun {
		return map[string]any{
			"changed": false,
			"dry_run": true,
			"summary": "校验通过，变更预览如下（未写入）",
			"preview": preview,
		}, nil
	}

	body := map[string]any{
		"id":          a.ID,
		"provider_id": a.ProviderID,
		"name":        a.Name,
		"config":      raw(a.Config),
		// enabled 恒显式给出：未指定时保留现状，新建缺省 true。
		"enabled": enabled,
	}
	var resp json.RawMessage
	summary := "渠道已更新: " + a.ID
	if created {
		resp, err = c.post(ctx, "/v1/admin/channels", body)
		summary = "渠道已创建: " + a.ID
	} else {
		resp, err = c.put(ctx, path, body)
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"changed":  true,
		"summary":  summary,
		"created":  created,
		"result":   raw(resp),
		"api_call": restCall(created, "/v1/admin/channels", a.ID),
	}, nil
}

// toolChannelTest 渠道试发：POST /v1/admin/channels/{id}/test。
// 这是真实发送（不可撤销），返回脱敏试发报告。
func toolChannelTest(ctx context.Context, c *Client, args json.RawMessage) (any, error) {
	var a channelTestArgs
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if err := checkID(a.ID); err != nil {
		return nil, err
	}
	body := map[string]any{}
	if a.Target != "" {
		body["target"] = a.Target
	}
	if len(a.Payload) > 0 {
		body["payload"] = a.Payload
	}
	resp, err := c.post(ctx, "/v1/admin/channels/"+url.PathEscape(a.ID)+"/test", body)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"changed":  true,
		"summary":  "渠道试发已执行（真实发送测试消息）: " + a.ID,
		"report":   raw(resp),
		"api_call": "POST /v1/admin/channels/" + a.ID + "/test",
	}, nil
}

// toolPluginInstall 从 Git 市场源安装插件（validate → dry_run → apply）：
//  1. validate：POST /v1/admin/market/resolve 识别仓库与插件清单（不落库）；
//  2. dry_run：返回将要安装的插件（id/version）供确认；
//  3. apply：POST /v1/admin/market/sources 登记源 + POST .../install 安装。
//
// plugin_id 可省略——仓库仅含一个插件时自动选择；多个插件时返回清单请 AI 指定后重试。
func toolPluginInstall(ctx context.Context, c *Client, args json.RawMessage) (any, error) {
	var a pluginInstallArgs
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if a.URL == "" {
		return nil, errors.New("url 必填（Git 插件市场源，如 https://github.com/org/repo）")
	}

	// ① validate：识别仓库（不落库），失败原文透传。
	resolveResp, err := c.post(ctx, "/v1/admin/market/resolve", map[string]any{"url": a.URL})
	if err != nil {
		return nil, err
	}
	var src struct {
		ID        string `json:"id"`
		LastError string `json:"last_error"`
		Plugins   []struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(resolveResp, &src); err != nil {
		return nil, fmt.Errorf("解析市场源识别结果失败: %w", err)
	}
	if src.LastError != "" {
		return nil, errors.New(src.LastError)
	}

	// ② dry_run：确定要安装的插件。
	pluginID := a.PluginID
	if pluginID == "" {
		switch len(src.Plugins) {
		case 0:
			return nil, fmt.Errorf("仓库 %s 未识别到插件", a.URL)
		case 1:
			pluginID = src.Plugins[0].ID
		default:
			names := make([]map[string]any, 0, len(src.Plugins))
			for _, p := range src.Plugins {
				names = append(names, map[string]any{"id": p.ID, "name": p.Name, "version": p.Version})
			}
			return map[string]any{
				"changed": false,
				"summary": fmt.Sprintf("仓库含 %d 个插件，请指定 plugin_id 后重新调用", len(src.Plugins)),
				"plugins": names,
			}, nil
		}
	} else if len(src.Plugins) > 0 {
		found := false
		for _, p := range src.Plugins {
			if p.ID == pluginID {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("仓库 %s 中没有插件 %s", a.URL, pluginID)
		}
	}

	// ③ apply：登记市场源（重复登记时复用已存在的源）→ 安装。
	createResp, err := c.post(ctx, "/v1/admin/market/sources", map[string]any{"url": a.URL})
	sourceID := ""
	if err != nil {
		if ae := apiErrorAs(err); ae == nil || ae.Status != http.StatusConflict {
			return nil, err
		}
		// 409：源已登记 → 按 URL 找回已有源。
		list, lerr := c.get(ctx, "/v1/admin/market/sources", nil)
		if lerr != nil {
			return nil, lerr
		}
		var sources []struct {
			ID  string `json:"id"`
			URL string `json:"url"`
		}
		if uerr := json.Unmarshal(list, &sources); uerr != nil {
			return nil, fmt.Errorf("解析市场源列表失败: %w", uerr)
		}
		for _, s := range sources {
			if s.URL == a.URL {
				sourceID = s.ID
				break
			}
		}
		if sourceID == "" {
			return nil, err // 409 但找不到对应源：透传原文
		}
	} else {
		var created struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(createResp, &created)
		sourceID = created.ID
	}
	if sourceID == "" {
		return nil, errors.New("市场源登记失败：未返回源 id")
	}
	inst, err := c.post(ctx, "/v1/admin/market/sources/"+url.PathEscape(sourceID)+"/install",
		map[string]any{"plugin_id": pluginID})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"changed":   true,
		"summary":   "插件已安装: " + pluginID,
		"source_id": sourceID,
		"install":   raw(inst),
		"api_call":  "POST /v1/admin/market/sources + POST /v1/admin/market/sources/" + sourceID + "/install",
	}, nil
}

// toolPluginUpload 未实现（占位工具）：.heraldplugin 是二进制 zip 包，不适合文本协议上传。
// 保留该工具名是为了在 tools/list 里向 AI 说明正确途径（管理台），调用即返回指引。
func toolPluginUpload(_ context.Context, _ *Client, _ json.RawMessage) (any, error) {
	return nil, errors.New("plugin_upload 未实现：.heraldplugin 二进制包不适合文本协议上传，请使用 herald 管理台（/admin → 插件 → 上传安装）")
}

// toolMessageReplay 重放死信：POST /v1/messages/{id}/replay（真实重新投递，不可撤销）。
func toolMessageReplay(ctx context.Context, c *Client, args json.RawMessage) (any, error) {
	var a messageReplayArgs
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if a.ID == "" {
		return nil, errors.New("id 必填")
	}
	resp, err := c.post(ctx, "/v1/messages/"+url.PathEscape(a.ID)+"/replay", map[string]any{})
	if err != nil {
		return nil, err
	}
	var replayed struct {
		Replayed int `json:"replayed"`
	}
	_ = json.Unmarshal(resp, &replayed)
	return map[string]any{
		"changed":  replayed.Replayed > 0,
		"summary":  fmt.Sprintf("已重放 %d 条投递（真实发送）: %s", replayed.Replayed, a.ID),
		"replayed": replayed.Replayed,
		"result":   raw(resp),
		"api_call": "POST /v1/messages/" + a.ID + "/replay",
	}, nil
}
