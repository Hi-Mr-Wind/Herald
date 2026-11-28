// 可关闭的一次性提示条：× 后 localStorage 记住，不再显示（不挡路原则）。
import { useState, type ReactNode } from 'react';
import './flow.css';

export type TipStripProps = {
  /** localStorage 键（每个提示一条）。 */
  storageKey: string;
  children: ReactNode;
};

export default function TipStrip({ storageKey, children }: TipStripProps) {
  const [visible, setVisible] = useState(() => {
    try {
      return localStorage.getItem(storageKey) !== '1';
    } catch {
      return true;
    }
  });
  if (!visible) return null;
  return (
    <div className="tip-strip">
      <span className="tip-text">{children}</span>
      <button
        type="button"
        className="tip-x"
        aria-label="不再显示"
        title="不再显示"
        onClick={() => {
          try {
            localStorage.setItem(storageKey, '1');
          } catch {
            /* localStorage 不可用时仅本次隐藏 */
          }
          setVisible(false);
        }}
      >
        ×
      </button>
    </div>
  );
}
