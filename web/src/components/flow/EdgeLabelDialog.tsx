// 边标签选择对话框：点边弹出，按源节点类型给合法标签（对齐 validate.go）。
// 教学化：每个选项带一句话说明（按源节点类型），error 选项说明目标约束。
import { useState } from 'react';
import './flow.css';
import type { FlowEdgeType } from './types';
import { edgeLabelRule } from './types';
import { edgeOptionDoc } from './content';

export type EdgeLabelDialogProps = {
  edge: FlowEdgeType;
  sourceType: string; // 源节点 type（condition/switch/loop/…）
  targetType: string;
  sourceId: string;
  targetId: string;
  onPick: (when: string | null) => void; // null = 清除标签
  onDelete: () => void;
  onClose: () => void;
};

export default function EdgeLabelDialog(props: EdgeLabelDialogProps) {
  const { edge, sourceType, targetType, sourceId, targetId, onPick, onDelete, onClose } = props;
  const rule = edgeLabelRule(sourceType);
  const current = edge.data?.when ?? '';
  const [free, setFree] = useState('');

  return (
    <div className="dialog-backdrop" onClick={onClose}>
      <div className="dialog" onClick={(e) => e.stopPropagation()}>
        <h2>设置连线含义</h2>
        <div className="flow-form">
          <div className="muted">
            <code>{sourceId}</code> → <code>{targetId}</code>（源类型 <code>{sourceType}</code>）
          </div>
          <label>这条线什么时候走？（存进 EdgeSpec.when）</label>
          <div className="edge-label-opts">
            {rule.presets.map((p) => (
              <button
                key={p}
                type="button"
                className={[current === p ? 'active' : '', p === 'error' ? 'err-opt' : ''].filter(Boolean).join(' ')}
                title={edgeOptionDoc(p, sourceType)}
                onClick={() => onPick(p)}
              >
                <span className="opt-key">{p}</span>
                <span className="opt-desc">{edgeOptionDoc(p, sourceType)}</span>
              </button>
            ))}
            {rule.allowEmpty && (
              <button type="button" className={current === '' ? 'active' : ''} onClick={() => onPick(null)}>
                <span className="opt-key">无标签</span>
                <span className="opt-desc">直接继续</span>
              </button>
            )}
          </div>
          {rule.free && (
            <>
              <label>或输入 switch case 值（线标签填可能的值）</label>
              <div className="row">
                <input
                  value={free}
                  placeholder="如 high / low / P1 / critical"
                  onChange={(e) => setFree(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter' && free.trim()) onPick(free.trim());
                  }}
                />
                <button type="button" onClick={() => free.trim() && onPick(free.trim())} style={{ flex: '0 0 auto' }}>
                  确定
                </button>
              </div>
              <div className="hint">求值结果等于「{free.trim() || '该值'}」时走这条线；都不匹配走 default 线。</div>
            </>
          )}
          <div className="hint">
            {rule.required
              ? `${sourceType} 出边必须带标签（condition=true|false|error；switch=case 值|default|error；loop=body|done|error）`
              : '该类型出边可无标签；error 边的前驱失败时激活，目标必须是 error-handler'}
          </div>
          {current && <div className="hint">{edgeOptionDoc(current, sourceType)}</div>}
          {current === 'error' && targetType !== 'error-handler' && (
            <div className="hint err">error 边的目标必须是 error-handler（当前目标类型 {targetType || '未知'}）</div>
          )}
          {current === 'body' && sourceType !== 'loop' && (
            <div className="hint">body 边允许：loop→body 成员、body 成员之间、末节点回连所属 loop</div>
          )}
        </div>
        <div className="actions">
          <button type="button" className="danger" onClick={onDelete}>
            删除连线
          </button>
          <button type="button" onClick={onClose}>
            关闭
          </button>
        </div>
      </div>
    </div>
  );
}
