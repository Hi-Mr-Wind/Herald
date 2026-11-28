// 编辑器图标集：单色几何线性 SVG（16px，stroke=currentColor，fill=none）。
// 替代旧的 emoji 图标 —— 每个节点类型一个 16px 线性图标，另附少量通用 UI
// 图标；不引入彩色堆叠，层级靠字重与明度。
import type { CSSProperties } from 'react';

export type IconProps = {
  size?: number;
  className?: string;
  style?: CSSProperties;
};

/** 图标基础描边（线性、圆角端点，随文字色着色）。 */
const STROKE: CSSProperties = {
  fill: 'none',
  stroke: 'currentColor',
  strokeWidth: 1.4,
  strokeLinecap: 'round',
  strokeLinejoin: 'round',
};

type Glyph = { d: string[]; circles?: { cx: number; cy: number; r: number }[] };

/** 每类节点一个几何图标（与 content.ts 的 NODE_GUIDE 类型键一一对应）。 */
const NODE_GLYPHS: Record<string, Glyph> = {
  // 触发：信号点 → 输出箭头（起点）。
  trigger: {
    d: ['M6.6 8h5.6', 'M10.4 6.1 12.6 8l-2.2 1.9'],
    circles: [{ cx: 3.8, cy: 8, r: 1.7 }],
  },
  // 条件分支：判断菱形。
  condition: { d: ['M8 2.7 13.3 8 8 13.3 2.7 8Z'] },
  // 多路分支：滑杆/多路选择（一进多出）。
  switch: {
    d: [
      'M2.7 13.2v-3.9',
      'M2.7 6.6V3.4',
      'M8 13.2V8.7',
      'M8 6V3.4',
      'M13.3 13.2v-2.2',
      'M13.3 8.3V3.4',
      'M1.1 8.5h3.2',
      'M6.4 7.3h3.2',
      'M11.7 10.1h3.2',
    ],
  },
  // 循环：闭合回路 + 箭头（重复执行）。
  loop: {
    d: [
      'M11.2 1.6 13.7 4l-2.5 2.4',
      'M3.4 7.4V6a2.6 2.6 0 0 1 2.6-2.6h7.7',
      'M4.8 14.4 2.3 12l2.5-2.4',
      'M12.6 8.6V10a2.6 2.6 0 0 1-2.6 2.6H2.3',
    ],
  },
  // 数据变换：双向箭头（输入 → 计算 → 输出）。
  transform: {
    d: ['M2.6 5.8h9.2', 'M10 4 11.9 5.8 10 7.6', 'M13.4 10.2H4.2', 'M6 8.4 4.1 10.2 6 12'],
  },
  // 模板渲染：文档 + 文本行。
  template: {
    d: ['M3.3 2.6h6.5l2.9 2.9v7.9H3.3Z', 'M9.6 2.8v2.9h2.9', 'M5.5 8.2h5', 'M5.5 10.6h5'],
  },
  // 脚本：尖括号 + 斜杠（</>）。
  script: {
    d: ['M5.6 4.6 2.2 8l3.4 3.4', 'M10.4 4.6 13.8 8l-3.4 3.4', 'M9.3 2.9 6.7 13.1'],
  },
  // 定时等待：时钟指针指向目标时刻（V 形双针 + 12 点刻度，与时长等待的 delay 区分）。
  'wait-until': {
    d: ['M8 8.2 5.3 5.8', 'M8 8.2 10.9 6.4', 'M8 3.4v1.1'],
    circles: [{ cx: 8, cy: 8.2, r: 4.9 }],
  },
  // 延迟：时钟。
  delay: {
    d: ['M8 4.5V8l2.4 1.6'],
    circles: [{ cx: 8, cy: 8, r: 5.3 }],
  },
  // 发送：纸飞机（投出）。
  send: { d: ['M14.5 1.7 7.2 9', 'M14.5 1.7 9.9 14.4 7.3 9.1 2 6.5Z'] },
  // 并行：一线分三路（并发分支）。
  fanout: {
    d: [
      'M2.4 8h3.8',
      'M6.2 8c2.6 0 2.4-4.5 7-4.5',
      'M6.2 8h7',
      'M6.2 8c2.6 0 2.4 4.5 7 4.5',
    ],
  },
  // 汇合：三路归一线。
  merge: {
    d: [
      'M13.6 8H9.8',
      'M9.8 8c-2.6 0-2.4-4.5-7-4.5',
      'M9.8 8h-7',
      'M9.8 8c-2.6 0-2.4 4.5-7 4.5',
    ],
  },
  // 错误兜底：盾牌（失败补救）。
  'error-handler': {
    d: ['M8 2.3 13 4.2v3.7c0 3-2.1 5.1-5 5.8-2.9-.7-5-2.8-5-5.8V4.2Z', 'M8 6.1v3.1', 'M8 11.1h.01'],
  },
  // 跳出循环：左括号 + 箭头破门而出。
  break: {
    d: ['M5 3H3v10h2', 'M8 8h5', 'M11 5.6 13.4 8 11 10.4'],
  },
};

/** 通用 UI 图标（对话框/提示条用，同样克制单色）。 */
const UI_GLYPHS: Record<string, Glyph> = {
  close: { d: ['M4.2 4.2 11.8 11.8', 'M11.8 4.2 4.2 11.8'] },
  check: { d: ['M3.2 8.4 6.5 11.6 12.8 4.8'] },
  presets: {
    d: ['M2.6 2.6h4.6v4.6H2.6Z', 'M8.8 2.6h4.6v4.6H8.8Z', 'M2.6 8.8h4.6v4.6H2.6Z', 'M8.8 8.8h4.6v4.6H8.8Z'],
  },
  /** 未知类型占位：小菱形（纯几何）。 */
  unknown: { d: ['M8 4.4 11.6 8 8 11.6 4.4 8Z'] },
};

function renderGlyph(g: Glyph, size: number, className?: string, style?: CSSProperties) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 16 16"
      className={className}
      style={style}
      aria-hidden
      focusable="false"
    >
      <g style={STROKE}>
        {(g.circles ?? []).map((c, i) => (
          <circle key={`c${i}`} cx={c.cx} cy={c.cy} r={c.r} />
        ))}
        {g.d.map((d, i) => (
          <path key={`d${i}`} d={d} />
        ))}
      </g>
    </svg>
  );
}

/** 节点类型图标（调色板 / 节点卡 / 图鉴 / 结果表 / 参数面板共用）。 */
export function NodeIcon({ type, size = 16, className, style }: IconProps & { type: string }) {
  return renderGlyph(NODE_GLYPHS[type] ?? UI_GLYPHS.unknown, size, className, style);
}

/** 通用 UI 图标：close / check / presets / unknown。 */
export function UiIcon({ name, size = 16, className, style }: IconProps & { name: string }) {
  return renderGlyph(UI_GLYPHS[name] ?? UI_GLYPHS.unknown, size, className, style);
}
