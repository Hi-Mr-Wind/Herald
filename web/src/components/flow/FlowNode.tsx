// 自定义工作流节点：类型图标 + 类型中文名 + 一句话（自解释卡片），
// hover title 显示图鉴完整说明；选中高亮；干跑/运行叠加状态用 st-* 类。
// 图标为单色几何 SVG（icons.tsx），层级靠字重与明度。
import { Handle, Position } from '@xyflow/react';
import type { NodeProps } from '@xyflow/react';
import '@xyflow/react/dist/style.css';
import './flow.css';
import type { FlowNodeType } from './types';
import { nodeSummary } from './mapping';
import { nodeGuideByType, nodeFullText } from './content';
import { NodeIcon } from './icons';

export default function FlowNode(props: NodeProps<FlowNodeType>) {
  const { data, selected } = props;
  const isTrigger = data.nodeType === 'trigger';
  const guide = nodeGuideByType[data.nodeType];
  return (
    <div
      className={[
        'flow-node',
        data.nodeType === 'trigger' ? 'trigger' : '',
        data.statusCls ?? '',
        selected ? 'selected-node' : '',
      ]
        .filter(Boolean)
        .join(' ')}
      title={guide ? nodeFullText(guide) : data.nodeType}
    >
      {!isTrigger && <Handle type="target" position={Position.Left} />}
      {/* 自解释抬头：图标 + 中文名 + 一句话 */}
      <div className="nt">
        <span className="nt-ico" aria-hidden>
          <NodeIcon type={data.nodeType} />
        </span>
        <span className="nt-zh">{guide?.zh ?? data.nodeType}</span>
        {guide && <span className="ns nt-brief"> · {guide.brief}</span>}
      </div>
      {/* 关键参数摘要（可读的技术行） */}
      <div className="ns nt-sum">{nodeSummary(data)}</div>
      {data.name ? <div className="ns">名称：{data.name}</div> : null}
      {data.wouldSend && data.wouldSend.length > 0 && (
        <div className="ns send-hint">将发送 → {data.wouldSend.join(', ')}</div>
      )}
      {data.statusLabel && <div className="ns st-label">{data.statusLabel}</div>}
      {data.badge && <div className="ns badge">{data.badge}</div>}
      <Handle type="source" position={Position.Right} />
    </div>
  );
}
