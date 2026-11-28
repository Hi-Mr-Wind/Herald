// 工作流预设库弹窗：8 张预设卡（名称 / 一句话 / 标签 / 小流程图 / 说明 / 使用）。
// 选择预设 → 画布为空直接填充；画布已有内容时先做替换/保留确认
// （替换 = 应用预设覆盖画布，保留 = 维持当前画布不应用）。
// 预设只是起点：填充后可任意修改，保存后与普通工作流无差别。
import { useEffect, useState } from 'react';
import './flow.css';
import type { WorkflowPreset } from '../../lib/presets';
import { WORKFLOW_PRESETS } from '../../lib/presets';
import { UiIcon } from './icons';

export type PresetGalleryProps = {
  open: boolean;
  /** 画布是否已有内容（非 trigger 节点）——选择时先确认替换/保留。 */
  hasContent: boolean;
  onUse: (preset: WorkflowPreset) => void;
  onClose: () => void;
};

export default function PresetGallery({ open, hasContent, onUse, onClose }: PresetGalleryProps) {
  const [pending, setPending] = useState<WorkflowPreset | null>(null);

  // 关闭时清掉待确认项；Esc 关闭。
  useEffect(() => {
    if (!open) setPending(null);
  }, [open]);
  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        if (pending) setPending(null);
        else onClose();
      }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [open, pending, onClose]);

  if (!open) return null;

  const pick = (p: WorkflowPreset) => {
    if (hasContent) setPending(p);
    else onUse(p);
  };

  return (
    <div className="dialog-backdrop preset-backdrop" onClick={onClose}>
      <div
        className="dialog preset-dialog"
        role="dialog"
        aria-label="工作流预设"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="preset-head">
          <h2>
            <UiIcon name="presets" className="preset-head-ico" />
            工作流预设
          </h2>
          <button type="button" className="preset-close" aria-label="关闭" title="关闭" onClick={onClose}>
            <UiIcon name="close" size={13} />
          </button>
        </div>
        <div className="hint">预设为起点：填充画布后可自由修改，保存后与普通工作流无差别。</div>

        <div className="preset-grid">
          {WORKFLOW_PRESETS.map((p) => (
            <div key={p.key} className="preset-card">
              <div className="preset-name">{p.name}</div>
              <div className="preset-summary">{p.summary}</div>
              <div className="preset-tags">
                {p.tags.map((t) => (
                  <span key={t} className="preset-tag">
                    {t}
                  </span>
                ))}
              </div>
              {p.flow && <div className="preset-flow">{p.flow}</div>}
              {p.note && <div className="preset-note">{p.note}</div>}
              <div className="preset-actions">
                <button type="button" className="primary" onClick={() => pick(p)}>
                  使用
                </button>
              </div>
            </div>
          ))}
        </div>

        {pending && (
          <div className="dialog-backdrop preset-confirm-backdrop" onClick={() => setPending(null)}>
            <div className="dialog preset-confirm" onClick={(e) => e.stopPropagation()}>
              <h2>替换当前画布？</h2>
              <div className="flow-form">
                <div className="hint">
                  画布已有内容。应用预设「{pending.name}」将替换全部节点与连线；也可以保留当前画布不应用。
                </div>
              </div>
              <div className="actions">
                <button type="button" onClick={() => setPending(null)}>
                  保留当前
                </button>
                <button
                  type="button"
                  className="primary"
                  onClick={() => {
                    const p = pending;
                    setPending(null);
                    onUse(p);
                  }}
                >
                  替换并应用
                </button>
              </div>
            </div>
          </div>
        )}
      </div>
    </div>
  );
}
