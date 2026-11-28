// 使用指引帮助面板（右侧抽屉）：三步上手 + 11 类节点图鉴 + 连线含义速查。
// 柔性化：右上角「×」/ Esc / 点遮罩均可关闭；三个分区默认折叠（连线速查默认展开），
// 展开状态 localStorage 记住；节点卡为「一句话 + 什么时候用 + 例子 + 输入→输出」紧凑卡。
// 文案照抄内容字典（content.ts），不删减语义。
import { useEffect, useState } from 'react';
import './flow.css';
import { NODE_GUIDE, QUICKSTART_STEPS, EDGE_CHEATSHEET } from './content';
import { NodeIcon, UiIcon } from './icons';
import NodeIoCard from './NodeIoCard';

export type HelpPanelProps = {
  open: boolean;
  onClose: () => void;
};

const HELP_OPEN_KEY = 'wf.help.open';

type HelpOpenState = {
  /** 三步上手 / 节点图鉴 / 连线速查 三个分区。 */
  quick: boolean;
  guide: boolean;
  edges: boolean;
  /** 图鉴内展开的节点类型（'' = 全折叠）。 */
  node: string;
};

const DEFAULT_OPEN: HelpOpenState = { quick: false, guide: false, edges: true, node: '' };

function loadOpen(): HelpOpenState {
  try {
    const raw = localStorage.getItem(HELP_OPEN_KEY);
    if (!raw) return DEFAULT_OPEN;
    const o = JSON.parse(raw) as Partial<HelpOpenState>;
    return {
      quick: o.quick === true,
      guide: o.guide === true,
      edges: o.edges !== false, // 默认展开
      node: typeof o.node === 'string' ? o.node : '',
    };
  } catch {
    return DEFAULT_OPEN;
  }
}

function saveOpen(s: HelpOpenState) {
  try {
    localStorage.setItem(HELP_OPEN_KEY, JSON.stringify(s));
  } catch {
    /* 忽略 */
  }
}

/** 分区折叠头。 */
function SecHead({ title, open, onToggle }: { title: string; open: boolean; onToggle: () => void }) {
  return (
    <button type="button" className="sec-head" aria-expanded={open} onClick={onToggle}>
      <span className="sec-caret" aria-hidden>
        {open ? '▾' : '▸'}
      </span>
      {title}
    </button>
  );
}

export default function HelpPanel({ open, onClose }: HelpPanelProps) {
  const [st, setSt] = useState<HelpOpenState>(loadOpen);

  // Esc 关闭。
  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [open, onClose]);

  if (!open) return null;

  const toggle = (patch: Partial<HelpOpenState>) => {
    setSt((prev) => {
      const next = { ...prev, ...patch };
      saveOpen(next);
      return next;
    });
  };

  return (
    <div className="help-backdrop" onClick={onClose}>
      <aside
        className="help-drawer"
        onClick={(e) => e.stopPropagation()}
        role="dialog"
        aria-label="使用指引"
      >
        <div className="help-head">
          <h2>使用指引</h2>
          <button type="button" onClick={onClose} aria-label="关闭">
            <UiIcon name="close" size={13} />
          </button>
        </div>

        {/* 一、三步上手（默认折叠） */}
        <section className="help-sec">
          <SecHead title="① 三步上手" open={st.quick} onToggle={() => toggle({ quick: !st.quick })} />
          {st.quick && (
            <ol className="help-steps">
              {QUICKSTART_STEPS.map((s, i) => (
                <li key={i}>{s}</li>
              ))}
            </ol>
          )}
        </section>

        {/* 二、11 类节点图鉴（默认折叠；节点卡=一句话+什么时候用+例子+输入→输出） */}
        <section className="help-sec">
          <SecHead title="② 11 类节点图鉴" open={st.guide} onToggle={() => toggle({ guide: !st.guide })} />
          {st.guide && (
            <div className="help-guide-list">
              {NODE_GUIDE.map((g) => {
                const open1 = st.node === g.type;
                const example = g.use?.replace(/^例：/, '');
                return (
                  <div key={g.type} className={`help-guide-item${open1 ? ' open' : ''}`}>
                    <button
                      type="button"
                      className="help-guide-head"
                      aria-expanded={open1}
                      onClick={() => toggle({ node: open1 ? '' : g.type })}
                    >
                      <span className="hg-ico" aria-hidden>
                        <NodeIcon type={g.type} />
                      </span>
                      <span className="hg-name">
                        <b>{g.zh}</b>
                        <code>{g.type}</code>
                      </span>
                      <span className="hg-brief">{g.brief}</span>
                      <span className="hg-caret" aria-hidden>
                        {open1 ? '▾' : '▸'}
                      </span>
                    </button>
                    {open1 && (
                      <div className="hg-body">
                        <p>
                          <b>什么时候用：</b>
                          {g.desc}
                        </p>
                        {example && (
                          <p className="hg-use">
                            <b>例子：</b>
                            {example}
                          </p>
                        )}
                        <NodeIoCard nodeType={g.type} compact />
                      </div>
                    )}
                  </div>
                );
              })}
            </div>
          )}
        </section>

        {/* 三、连线含义速查（默认展开） */}
        <section className="help-sec">
          <SecHead title="③ 连线含义速查" open={st.edges} onToggle={() => toggle({ edges: !st.edges })} />
          {st.edges && (
            <ul className="help-edges">
              {EDGE_CHEATSHEET.map((e) => (
                <li key={e.text}>
                  <span className={`edge-swatch ${e.tone}`} aria-hidden />
                  {e.text}
                </li>
              ))}
            </ul>
          )}
        </section>
      </aside>
    </div>
  );
}
