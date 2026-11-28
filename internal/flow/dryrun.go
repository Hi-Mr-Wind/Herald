package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/store"
)

// DryRun 在内存中模拟执行（不写库、不发真实投递），返回每节点预览。
// delay/send 等待语义虚拟为立即成功；send 节点在 WouldSend 登记将投递的渠道 ID。
func DryRun(ctx context.Context, st store.Store, plugins *plugin.Registry, spec core.PipelineSpec, input Input) (*Preview, error) {
	return DryRunWith(ctx, st, plugins, spec, DryRunOptions{Input: input})
}

// DryRunWith 是 DryRun 的完整形态：额外支持按节点注入模拟结果（NodeOverride），
// 让编辑者可以推演失败分支（例如把 send 模拟成失败来验证 error 边与兜底链）。
func DryRunWith(ctx context.Context, st store.Store, plugins *plugin.Registry, spec core.PipelineSpec, opts DryRunOptions) (*Preview, error) {
	if err := Validate(spec); err != nil {
		return nil, fmt.Errorf("flow: 干跑校验失败: %w", err)
	}
	now := time.Now()
	run := store.RunRecord{
		ID:        "dry-run",
		Status:    core.RunStatusRunning,
		CreatedAt: now,
		UpdatedAt: now,
	}
	r := NewRunner(st, plugins, nil, nil)
	e := newExec(r, &run, spec, opts.Input, nil, true)
	overrides, err := normalizeOverrides(spec, opts.Overrides)
	if err != nil {
		return nil, err
	}
	e.overrides = overrides
	if err := e.walk(ctx); err != nil {
		return nil, err
	}
	return e.preview(), nil
}

// normalizeOverrides 校验并规整节点模拟注入：节点必须存在、模式只能是
// fail/success（大小写不敏感）、success 的 output 必须是合法 JSON。
func normalizeOverrides(spec core.PipelineSpec, in map[string]NodeOverride) (map[string]NodeOverride, error) {
	if len(in) == 0 {
		return nil, nil
	}
	ids := make(map[string]bool, len(spec.Nodes))
	for _, n := range spec.Nodes {
		ids[n.ID] = true
	}
	out := make(map[string]NodeOverride, len(in))
	for id, o := range in {
		if !ids[id] {
			return nil, fmt.Errorf("flow: 模拟节点 %q 不存在于工作流", id)
		}
		mode := strings.ToLower(strings.TrimSpace(o.Mode))
		switch mode {
		case "fail", "success":
		case "":
			mode = "success" // 只给 output/error 时按成功/失败字段推断
			if strings.TrimSpace(o.Error) != "" {
				mode = "fail"
			}
		default:
			return nil, fmt.Errorf("flow: 节点 %q 的模拟模式 %q 非法（只能是 fail/success）", id, o.Mode)
		}
		if mode == "success" && len(o.Output) > 0 {
			var v any
			if err := json.Unmarshal(o.Output, &v); err != nil {
				return nil, fmt.Errorf("flow: 节点 %q 的模拟输出不是合法 JSON: %w", id, err)
			}
		}
		o.Mode = mode
		out[id] = o
	}
	return out, nil
}

// preview 按 spec.Nodes 顺序组装节点预览（body 节点取最后一次迭代的记录）。
func (e *exec) preview() *Preview {
	nodes := make([]NodePreview, 0, len(e.spec.Nodes))
	for _, n := range e.spec.Nodes {
		iter := -1
		if e.bodyOf[n.ID] != "" {
			iter = e.lastBodyIteration(n.ID)
		}
		rec := e.recs[recKey(n.ID, iter)]
		status := rec.Status
		if status == "" {
			status = core.NodeStatusPending
		}
		np := NodePreview{
			ID:     n.ID,
			Type:   n.Type,
			Status: status,
			Error:  rec.Error,
		}
		if o, ok := e.overrides[n.ID]; ok {
			np.Simulated = o.Mode
		}
		if len(rec.Output) > 0 {
			s := string(rec.Output)
			if len(s) > outputPreviewLimit {
				s = s[:outputPreviewLimit]
			}
			np.OutputPreview = s
		}
		if ws := e.wouldSend[n.ID]; len(ws) > 0 {
			np.WouldSend = ws
		}
		nodes = append(nodes, np)
	}
	return &Preview{Nodes: nodes}
}

// lastBodyIteration 返回 body 节点已执行的最大迭代序号（无记录时 -1）。
func (e *exec) lastBodyIteration(nodeID string) int {
	best := -1
	for _, rec := range e.recs {
		if rec.NodeID == nodeID && rec.Iteration > best {
			best = rec.Iteration
		}
	}
	return best
}
