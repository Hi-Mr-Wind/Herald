// 空画布引导卡：画布无节点时显示轻量引导（一行步骤 + 操作按钮），可「×」关闭；
// 关闭后画布角落出现小小的「?」浮动按钮可重新打开（index.tsx 渲染，状态 localStorage 记住）。
// 入口按钮：「从预设开始」（预设库）与「填充升级链示例」（快捷示例）。
import './flow.css';
import {
  EMPTY_GUIDE_STEPS,
  GUIDE_DISMISS_KEY,
  GUIDE_REOPEN_TITLE,
  TEMPLATE_BUTTON_LABEL,
  TEMPLATE_BUTTON_TITLE,
} from './content';

export type EmptyCanvasGuideProps = {
  /** 打开预设库（从预设开始）。 */
  onPreset?: () => void;
  onTemplate: () => void; // 填充「升级链」示例
  onOpenHelp?: () => void;
  onDismiss: () => void;
};

/** 关闭状态读写（localStorage 记住，本次会话及以后不再弹）。 */
export function isGuideDismissed(): boolean {
  try {
    return localStorage.getItem(GUIDE_DISMISS_KEY) === '1';
  } catch {
    return false;
  }
}

export function setGuideDismissed(v: boolean) {
  try {
    if (v) localStorage.setItem(GUIDE_DISMISS_KEY, '1');
    else localStorage.removeItem(GUIDE_DISMISS_KEY);
  } catch {
    /* localStorage 不可用时仅内存生效 */
  }
}

export default function EmptyCanvasGuide({ onPreset, onTemplate, onOpenHelp, onDismiss }: EmptyCanvasGuideProps) {
  return (
    <div className="empty-guide">
      <div className="empty-guide-card">
        <button type="button" className="eg-close" aria-label="关闭引导" title="关闭引导" onClick={onDismiss}>
          ×
        </button>
        <div className="eg-title">开始搭建</div>
        <div className="eg-steps">{EMPTY_GUIDE_STEPS}</div>
        <div className="eg-actions">
          {onPreset && (
            <button type="button" className="primary" title="打开预设库" onClick={onPreset}>
              从预设开始
            </button>
          )}
          <button type="button" title={TEMPLATE_BUTTON_TITLE} onClick={onTemplate}>
            {TEMPLATE_BUTTON_LABEL}
          </button>
          {onOpenHelp && (
            <button type="button" onClick={onOpenHelp}>
              使用指引
            </button>
          )}
        </div>
      </div>
    </div>
  );
}

/** 画布角落的「?」浮动按钮（引导关闭后出现，可重新打开）。 */
export function GuideReopenButton({ onReopen }: { onReopen: () => void }) {
  return (
    <button type="button" className="empty-guide-fab" title={GUIDE_REOPEN_TITLE} aria-label={GUIDE_REOPEN_TITLE} onClick={onReopen}>
      ?
    </button>
  );
}
