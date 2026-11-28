// 节点调色板（右侧「节点」面板）：按分组展示，点击即在画布居中添加节点。
// 每行 = 图标 + 中文名 + 类型（一句话说明放 title 悬停，界面保持清爽）。
import './flow.css';
import { PALETTE_GROUPS } from './types';
import { nodeGuideByType, nodeFullText } from './content';
import { NodeIcon } from './icons';
import TipStrip from './TipStrip';

export type PaletteProps = {
  onAdd: (nodeType: string) => void;
};

export default function Palette({ onAdd }: PaletteProps) {
  return (
    <div className="card">
      <h2>节点</h2>
      <div className="pal-groups">
        {PALETTE_GROUPS.map((group) => (
          <div className="pal-group" key={group.title}>
            <div className="pal-group-title">{group.title}</div>
            <div className="pal-grid">
              {group.items.map((it) => {
                const g = nodeGuideByType[it.type];
                return (
                  <button
                    key={it.type}
                    type="button"
                    className="pal-item"
                    title={g ? nodeFullText(g) : `添加 ${it.type} 节点`}
                    onClick={() => onAdd(it.type)}
                  >
                    <span className="pal-ico" aria-hidden>
                      <NodeIcon type={it.type} />
                    </span>
                    <span className="pal-name">{g?.zh ?? it.type}</span>
                    <span className="pal-type">{it.type}</span>
                  </button>
                );
              })}
            </div>
          </div>
        ))}
      </div>
      <div className="flow-form">
        <div className="hint">点击添加到画布居中，拖动摆位；触发器全画布固定一个。悬停看说明。</div>
        <TipStrip storageKey="wf.tip.paletteHelp">全部节点图鉴见「使用指引」。</TipStrip>
      </div>
    </div>
  );
}
