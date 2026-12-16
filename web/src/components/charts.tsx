// 手写 SVG 图表组件（零第三方依赖）：投递趋势折线/面积图 + 系统资源双轴曲线 + 吞吐迷你走势 + 渠道迷你条形。
// 纯坐标函数（buildTrendModel / buildResourceModel / buildSparkModel / fmtCompact / fmtBucketTime）全部导出，供自查脚本验证极值、空数据与单点坐标。
import { useMemo, useState } from 'react';
import type { MouseEvent as ReactMouseEvent } from 'react';
import type { MetricsBucket } from '../api/types';
import { useTheme } from '../lib/theme';

// —— 配色（与 styles.css 语义色保持一致；CSS 场景使用变量字符串，SVG 属性按当前主题取实际色值） ——
export const SERIES = {
  sent: 'var(--chart-sent)',
  retried: 'var(--chart-retried)',
  dead: 'var(--chart-dead)',
} as const;

// 系统资源双轴配色：堆内存蓝色实线 / 协程数琥珀虚线（实虚由 strokeDasharray 区分，不单靠颜色）
export const SYS_SERIES = {
  heap: 'var(--chart-heap)',
  gor: 'var(--chart-gor)',
} as const;

const PALETTE = {
  light: {
    sent: '#16855b',
    retried: '#a5670a',
    dead: '#c93b48',
    heap: '#2563eb',
    gor: '#a5670a',
    axisLine: 'rgba(100, 116, 139, 0.22)',
    axisText: '#5f6f86',
    tipBg: '#ffffff',
    tipBorder: '#d9e2ef',
    tipText: '#172033',
    pointStroke: '#ffffff',
    track: 'rgba(15, 23, 42, 0.08)',
  },
  dark: {
    sent: '#4db883',
    retried: '#d4a24c',
    dead: '#e06c75',
    heap: '#4d9be6',
    gor: '#d4a24c',
    axisLine: 'rgba(126, 140, 164, 0.12)',
    axisText: '#7e8ca4',
    tipBg: '#16223a',
    tipBorder: '#2a3a5c',
    tipText: '#e3eaf5',
    pointStroke: '#0b1220',
    track: 'rgba(255, 255, 255, 0.05)',
  },
} as const;

const FONT = '"Segoe UI", system-ui, -apple-system, sans-serif';

// —— 纯函数 ——

/** 紧凑数字：1234 → 1.2k，3400000 → 3.4M（坐标轴刻度用）。 */
export function fmtCompact(n: number): string {
  if (!Number.isFinite(n)) return '0';
  const abs = Math.abs(n);
  const trim = (v: number) => String(Math.round(v * 10) / 10);
  if (abs >= 1e6) return trim(n / 1e6) + 'M';
  if (abs >= 1e3) return trim(n / 1e3) + 'k';
  return trim(n);
}

/** 桶时间标签：跨度 ≤ 25 小时显示时:分，否则显示 月/日。 */
export function fmtBucketTime(t: number, spanSec: number): string {
  const d = new Date(t * 1000);
  if (Number.isNaN(d.getTime())) return '';
  if (spanSec <= 25 * 3600) {
    return d.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', hour12: false });
  }
  return d.toLocaleDateString('zh-CN', { month: '2-digit', day: '2-digit' });
}

/** 上取整到「整齐」的轴上限（1/2/5 × 10^k），保证 yMax ≥ v。 */
export function niceCeil(v: number): number {
  if (!Number.isFinite(v) || v <= 0) return 1;
  const p = Math.pow(10, Math.floor(Math.log10(v)));
  const m = v / p;
  const nice = m <= 1 ? 1 : m <= 2 ? 2 : m <= 5 ? 5 : 10;
  return nice * p;
}

export interface TrendPoint {
  x: number;
  ySent: number;
  yRetried: number;
  yDead: number;
  bucket: MetricsBucket;
}

/** 系统资源历史采样点（b-sys 契约：metrics/summary.sys_history，60 点升序）。 */
export interface SysHistoryPoint {
  t: number; // Unix 秒
  heap_mb: number;
  heap_sys_mb?: number;
  goroutines: number;
}

export interface TrendModel {
  width: number;
  height: number;
  padL: number;
  padR: number;
  padT: number;
  padB: number;
  innerW: number;
  innerH: number;
  baseY: number;
  yMax: number;
  yTicks: { v: number; y: number; label: string }[];
  xTicks: { x: number; label: string }[];
  points: TrendPoint[];
  spanSec: number;
}

/**
 * 把桶数据映射成 SVG 坐标。空数据返回 null（调用方渲染「暂无数据」）。
 * 单点：x 落在绘图区水平中心；全零：yMax 回退为 1，避免除零。
 */
export function buildTrendModel(
  data: MetricsBucket[],
  width = 800,
  height = 260,
  padL = 46,
  padR = 16,
  padT = 14,
  padB = 26,
): TrendModel | null {
  if (!data || data.length === 0) return null;
  const innerW = width - padL - padR;
  const innerH = height - padT - padB;
  const baseY = padT + innerH;

  let rawMax = 0;
  for (const b of data) {
    rawMax = Math.max(rawMax, b.sent, b.retried, b.dead);
  }
  const yMax = niceCeil(rawMax) || 1; // 全零 → 1，保证 y 映射有限

  const n = data.length;
  const xOf = (i: number) => (n === 1 ? padL + innerW / 2 : padL + (i / (n - 1)) * innerW);
  const yOf = (v: number) => padT + innerH * (1 - v / yMax);

  const points: TrendPoint[] = data.map((b, i) => ({
    x: xOf(i),
    ySent: yOf(b.sent),
    yRetried: yOf(b.retried),
    yDead: yOf(b.dead),
    bucket: b,
  }));

  const yTicks = [0, 0.25, 0.5, 0.75, 1].map((f) => {
    const v = yMax * f;
    return { v, y: yOf(v), label: fmtCompact(v) };
  });

  const tFirst = data[0].t;
  const tLast = data[n - 1].t;
  const spanSec = Math.max(0, tLast - tFirst);
  const xTickCount = Math.min(5, n);
  const xTicks: { x: number; label: string }[] = [];
  const seen = new Set<number>();
  for (let k = 0; k < xTickCount; k++) {
    const i = xTickCount === 1 ? 0 : Math.round((k / (xTickCount - 1)) * (n - 1));
    if (seen.has(i)) continue;
    seen.add(i);
    xTicks.push({ x: xOf(i), label: fmtBucketTime(data[i].t, spanSec) });
  }

  return {
    width, height, padL, padR, padT, padB, innerW, innerH, baseY,
    yMax, yTicks, xTicks, points, spanSec,
  };
}

/** 折线路径（单点返回空串，由圆点负责可见性）。 */
function linePath(points: { x: number; y: number }[]): string {
  return points.map((p, i) => (i === 0 ? 'M' : 'L') + p.x.toFixed(2) + ' ' + p.y.toFixed(2)).join(' ');
}

// —— 系统资源双轴模型（左轴堆内存 MB / 右轴协程数） ——

export interface ResourcePoint {
  x: number;
  yHeap: number;
  yGor: number;
  p: SysHistoryPoint;
}

export interface ResourceModel {
  width: number;
  height: number;
  padL: number;
  padR: number;
  padT: number;
  padB: number;
  innerW: number;
  innerH: number;
  baseY: number;
  heapMax: number;
  gorMax: number;
  /** 左轴刻度（堆内存 MB）。 */
  yTicks: { v: number; y: number; label: string }[];
  /** 右轴刻度（协程数）。 */
  yTicksRight: { v: number; y: number; label: string }[];
  xTicks: { x: number; label: string }[];
  points: ResourcePoint[];
  spanSec: number;
}

/**
 * 把系统资源历史点映射成双轴 SVG 坐标（左轴堆内存 MB / 右轴协程数）。
 * 空数据（或全部非法点）返回 null（调用方渲染「暂无数据」）；单点居中，全零回退 1 避免除零。
 */
export function buildResourceModel(
  data: SysHistoryPoint[],
  width = 800,
  height = 260,
  padL = 46,
  padR = 46,
  padT = 14,
  padB = 26,
): ResourceModel | null {
  const rows = (data ?? []).filter(
    (d) => !!d && Number.isFinite(d.t) && Number.isFinite(d.heap_mb) && Number.isFinite(d.goroutines),
  );
  if (rows.length === 0) return null;
  const innerW = width - padL - padR;
  const innerH = height - padT - padB;
  const baseY = padT + innerH;

  let rawHeap = 0;
  let rawGor = 0;
  for (const d of rows) {
    rawHeap = Math.max(rawHeap, d.heap_mb);
    rawGor = Math.max(rawGor, d.goroutines);
  }
  const heapMax = niceCeil(rawHeap) || 1;
  const gorMax = niceCeil(rawGor) || 1;

  const n = rows.length;
  const xOf = (i: number) => (n === 1 ? padL + innerW / 2 : padL + (i / (n - 1)) * innerW);
  const yHeapOf = (v: number) => padT + innerH * (1 - v / heapMax);
  const yGorOf = (v: number) => padT + innerH * (1 - v / gorMax);

  const points: ResourcePoint[] = rows.map((d, i) => ({
    x: xOf(i),
    yHeap: yHeapOf(d.heap_mb),
    yGor: yGorOf(d.goroutines),
    p: d,
  }));

  const yTicks = [0, 0.25, 0.5, 0.75, 1].map((f) => {
    const v = heapMax * f;
    return { v, y: yHeapOf(v), label: fmtCompact(v) };
  });
  const yTicksRight = [0, 0.25, 0.5, 0.75, 1].map((f) => {
    const v = gorMax * f;
    return { v, y: yGorOf(v), label: fmtCompact(v) };
  });

  const tFirst = rows[0].t;
  const tLast = rows[n - 1].t;
  const spanSec = Math.max(0, tLast - tFirst);
  const xTickCount = Math.min(5, n);
  const xTicks: { x: number; label: string }[] = [];
  const seen = new Set<number>();
  for (let k = 0; k < xTickCount; k++) {
    const i = xTickCount === 1 ? 0 : Math.round((k / (xTickCount - 1)) * (n - 1));
    if (seen.has(i)) continue;
    seen.add(i);
    xTicks.push({ x: xOf(i), label: fmtBucketTime(rows[i].t, spanSec) });
  }

  return {
    width, height, padL, padR, padT, padB, innerW, innerH, baseY,
    heapMax, gorMax, yTicks, yTicksRight, xTicks, points, spanSec,
  };
}

// —— 组件 ——

export interface TrendChartProps {
  data: MetricsBucket[];
  /** viewBox 高度，默认 260。 */
  height?: number;
}

/** 投递趋势图：sent 绿 / retried 黄 / dead 红，时间轴刻度 + hover 提示，空数据显示「暂无数据」。 */
export function TrendChart({ data, height = 260 }: TrendChartProps) {
  const model = useMemo(() => buildTrendModel(data, 800, height), [data, height]);
  const [hover, setHover] = useState<number | null>(null);
  const c = PALETTE[useTheme()];

  if (!model) {
    return (
      <div className="chart-empty" role="status">
        暂无数据
      </div>
    );
  }

  const { points, yTicks, xTicks, padL, padT, innerW, innerH, baseY, width } = model;
  const n = points.length;

  const onMove = (e: ReactMouseEvent<SVGElement>) => {
    const rect = e.currentTarget.getBoundingClientRect();
    if (rect.width === 0) return;
    const px = ((e.clientX - rect.left) / rect.width) * width;
    const ratio = (px - padL) / innerW;
    const idx = Math.min(n - 1, Math.max(0, Math.round(ratio * (n - 1))));
    setHover(idx);
  };

  const hp = hover !== null ? points[hover] : null;
  // 提示框位置：默认在点右侧 12px，越界翻到左侧
  const tipW = 168;
  const tipH = 72;
  let tipX = hp ? hp.x + 12 : 0;
  if (hp && tipX + tipW > width - 4) tipX = hp.x - tipW - 12;
  const tipY = padT + 6;

  return (
    <svg
      className="trend-svg"
      viewBox={`0 0 ${width} ${model.height}`}
      preserveAspectRatio="xMidYMid meet"
      role="img"
      aria-label="投递趋势图"
      onMouseMove={onMove}
      onMouseLeave={() => setHover(null)}
    >
      {/* 横向网格与 y 刻度 */}
      {yTicks.map((t) => (
        <g key={'y' + t.v}>
          <line x1={padL} x2={width - model.padR} y1={t.y} y2={t.y} stroke={c.axisLine} strokeWidth={1} />
          <text x={padL - 8} y={t.y + 3.5} textAnchor="end" fontSize={10} fill={c.axisText} fontFamily={FONT}>
            {t.label}
          </text>
        </g>
      ))}
      {/* x 刻度 */}
      {xTicks.map((t, i) => (
        <text key={'x' + i} x={t.x} y={baseY + 16} textAnchor="middle" fontSize={10} fill={c.axisText} fontFamily={FONT}>
          {t.label}
        </text>
      ))}
      {/* sent 面积（单色浅填充，非渐变） */}
      {n >= 2 && (
        <path
          d={linePath(points.map((p) => ({ x: p.x, y: p.ySent }))) + ` L ${points[n - 1].x.toFixed(2)} ${baseY} L ${points[0].x.toFixed(2)} ${baseY} Z`}
          fill={c.sent}
          fillOpacity={0.1}
          stroke="none"
        />
      )}
      {/* 三条折线 */}
      <path d={linePath(points.map((p) => ({ x: p.x, y: p.ySent })))} fill="none" stroke={c.sent} strokeWidth={1.8} />
      <path d={linePath(points.map((p) => ({ x: p.x, y: p.yRetried })))} fill="none" stroke={c.retried} strokeWidth={1.5} />
      <path d={linePath(points.map((p) => ({ x: p.x, y: p.yDead })))} fill="none" stroke={c.dead} strokeWidth={1.5} />
      {/* 点标记（点少时恒显，保证单点可见） */}
      {n <= 80 &&
        points.map((p, i) => (
          <g key={'p' + i}>
            <circle cx={p.x} cy={p.ySent} r={2.2} fill={c.sent} />
            <circle cx={p.x} cy={p.yRetried} r={1.8} fill={c.retried} />
            <circle cx={p.x} cy={p.yDead} r={1.8} fill={c.dead} />
          </g>
        ))}
      {/* hover：竖线 + 提示框 */}
      {hp && (
        <g pointerEvents="none">
          <line x1={hp.x} x2={hp.x} y1={padT} y2={baseY} stroke={c.axisText} strokeWidth={1} strokeDasharray="3 3" />
          <circle cx={hp.x} cy={hp.ySent} r={3.4} fill={c.sent} stroke={c.pointStroke} strokeWidth={1.2} />
          <rect x={tipX} y={tipY} width={tipW} height={tipH} rx={6} fill={c.tipBg} stroke={c.tipBorder} strokeWidth={1} />
          <text x={tipX + 10} y={tipY + 17} fontSize={10.5} fill={c.tipText} fontFamily={FONT}>
            {fmtBucketTime(hp.bucket.t, model.spanSec)}
          </text>
          <text x={tipX + 10} y={tipY + 33} fontSize={10.5} fill={c.sent} fontFamily={FONT}>
            发送 {hp.bucket.sent}
          </text>
          <text x={tipX + 10} y={tipY + 48} fontSize={10.5} fill={c.retried} fontFamily={FONT}>
            重试 {hp.bucket.retried}
          </text>
          <text x={tipX + 10} y={tipY + 63} fontSize={10.5} fill={c.dead} fontFamily={FONT}>
            死信 {hp.bucket.dead}
          </text>
        </g>
      )}
      {/* 命中层：整块绘图区接收鼠标；title 兜底 hover 提示 */}
      <rect
        x={padL}
        y={padT}
        width={innerW}
        height={innerH}
        fill="transparent"
        onMouseMove={onMove}
        onMouseLeave={() => setHover(null)}
      >
        <title>{hp ? `${fmtBucketTime(hp.bucket.t, model.spanSec)} · 发送 ${hp.bucket.sent} · 重试 ${hp.bucket.retried} · 死信 ${hp.bucket.dead}` : '移动鼠标查看数值'}</title>
      </rect>
    </svg>
  );
}

// —— 系统资源曲线（b-sys：堆内存 + 协程数） ——

export interface ResourceChartProps {
  data: SysHistoryPoint[];
  /** viewBox 高度，默认 260。 */
  height?: number;
}

/** 系统资源曲线：堆内存实线（左轴 MB）+ 协程数虚线（右轴），时间轴刻度 + hover 数值提示，空数据显示「暂无数据」。 */
export function ResourceChart({ data, height = 260 }: ResourceChartProps) {
  const model = useMemo(() => buildResourceModel(data, 800, height), [data, height]);
  const [hover, setHover] = useState<number | null>(null);
  const c = PALETTE[useTheme()];

  if (!model) {
    return (
      <div className="chart-empty" role="status">
        暂无数据
      </div>
    );
  }

  const { points, yTicks, yTicksRight, xTicks, padL, padR, padT, innerW, innerH, baseY, width } = model;
  const n = points.length;

  const onMove = (e: ReactMouseEvent<SVGElement>) => {
    const rect = e.currentTarget.getBoundingClientRect();
    if (rect.width === 0) return;
    const px = ((e.clientX - rect.left) / rect.width) * width;
    const ratio = (px - padL) / innerW;
    const idx = Math.min(n - 1, Math.max(0, Math.round(ratio * (n - 1))));
    setHover(idx);
  };

  const hp = hover !== null ? points[hover] : null;
  // 提示框位置：默认在点右侧 12px，越界翻到左侧
  const tipW = 168;
  const tipH = 58;
  let tipX = hp ? hp.x + 12 : 0;
  if (hp && tipX + tipW > width - 4) tipX = hp.x - tipW - 12;
  const tipY = padT + 6;

  return (
    <svg
      className="trend-svg"
      viewBox={`0 0 ${width} ${model.height}`}
      preserveAspectRatio="xMidYMid meet"
      role="img"
      aria-label="系统资源曲线"
      onMouseMove={onMove}
      onMouseLeave={() => setHover(null)}
    >
      {/* 横向网格与左轴刻度（堆内存 MB） */}
      {yTicks.map((t) => (
        <g key={'yh' + t.v}>
          <line x1={padL} x2={width - padR} y1={t.y} y2={t.y} stroke={c.axisLine} strokeWidth={1} />
          <text x={padL - 8} y={t.y + 3.5} textAnchor="end" fontSize={10} fill={c.axisText} fontFamily={FONT}>
            {t.label}
          </text>
        </g>
      ))}
      {/* 右轴刻度（协程数） */}
      {yTicksRight.map((t) => (
        <text key={'yg' + t.v} x={width - padR + 8} y={t.y + 3.5} textAnchor="start" fontSize={10} fill={c.axisText} fontFamily={FONT}>
          {t.label}
        </text>
      ))}
      {/* x 刻度 */}
      {xTicks.map((t, i) => (
        <text key={'x' + i} x={t.x} y={baseY + 16} textAnchor="middle" fontSize={10} fill={c.axisText} fontFamily={FONT}>
          {t.label}
        </text>
      ))}
      {/* 堆内存浅面积（单色浅填充，非渐变） */}
      {n >= 2 && (
        <path
          d={linePath(points.map((p) => ({ x: p.x, y: p.yHeap }))) + ` L ${points[n - 1].x.toFixed(2)} ${baseY} L ${points[0].x.toFixed(2)} ${baseY} Z`}
          fill={c.heap}
          fillOpacity={0.1}
          stroke="none"
        />
      )}
      {/* 堆内存实线 + 协程数虚线（双轴/双色） */}
      <path d={linePath(points.map((p) => ({ x: p.x, y: p.yHeap })))} fill="none" stroke={c.heap} strokeWidth={1.8} />
      <path
        d={linePath(points.map((p) => ({ x: p.x, y: p.yGor })))}
        fill="none"
        stroke={c.gor}
        strokeWidth={1.5}
        strokeDasharray="5 4"
      />
      {/* 点标记（点少时恒显，保证单点可见） */}
      {n <= 80 &&
        points.map((p, i) => (
          <g key={'p' + i}>
            <circle cx={p.x} cy={p.yHeap} r={2.2} fill={c.heap} />
            <circle cx={p.x} cy={p.yGor} r={1.8} fill={c.gor} />
          </g>
        ))}
      {/* hover：竖线 + 提示框 */}
      {hp && (
        <g pointerEvents="none">
          <line x1={hp.x} x2={hp.x} y1={padT} y2={baseY} stroke={c.axisText} strokeWidth={1} strokeDasharray="3 3" />
          <circle cx={hp.x} cy={hp.yHeap} r={3.4} fill={c.heap} stroke={c.pointStroke} strokeWidth={1.2} />
          <circle cx={hp.x} cy={hp.yGor} r={3.4} fill={c.gor} stroke={c.pointStroke} strokeWidth={1.2} />
          <rect x={tipX} y={tipY} width={tipW} height={tipH} rx={6} fill={c.tipBg} stroke={c.tipBorder} strokeWidth={1} />
          <text x={tipX + 10} y={tipY + 17} fontSize={10.5} fill={c.tipText} fontFamily={FONT}>
            {fmtBucketTime(hp.p.t, model.spanSec)}
          </text>
          <text x={tipX + 10} y={tipY + 33} fontSize={10.5} fill={c.heap} fontFamily={FONT}>
            堆内存 {hp.p.heap_mb.toFixed(1)} MB
          </text>
          <text x={tipX + 10} y={tipY + 48} fontSize={10.5} fill={c.gor} fontFamily={FONT}>
            协程 {hp.p.goroutines}
          </text>
        </g>
      )}
      {/* 命中层：整块绘图区接收鼠标；title 兜底 hover 提示 */}
      <rect
        x={padL}
        y={padT}
        width={innerW}
        height={innerH}
        fill="transparent"
        onMouseMove={onMove}
        onMouseLeave={() => setHover(null)}
      >
        <title>
          {hp
            ? `${fmtBucketTime(hp.p.t, model.spanSec)} · 堆内存 ${hp.p.heap_mb.toFixed(1)} MB · 协程 ${hp.p.goroutines}`
            : '移动鼠标查看数值'}
        </title>
      </rect>
    </svg>
  );
}

// —— 迷你 sparkline（吞吐面板） ——

export interface SparkModel {
  width: number;
  height: number;
  /** 折线路径（单点为空串，由末点圆点负责可见性）。 */
  linePath: string;
  /** 面积路径（单点为空串）。 */
  areaPath: string;
  lastX: number;
  lastY: number;
  min: number;
  max: number;
  count: number;
}

/**
 * 迷你走势图坐标映射。空序列返回 null（调用方渲染「暂无数据」）。
 * 单点：居中显示；全平序列：水平居中线，避免贴底误读。
 */
export function buildSparkModel(values: number[], width = 220, height = 48): SparkModel | null {
  const vals = (values ?? []).filter((v) => Number.isFinite(v));
  if (vals.length === 0) return null;
  const n = vals.length;
  const min = Math.min(...vals);
  const max = Math.max(...vals);
  const flat = max === min;
  const padY = 5;
  const innerH = height - padY * 2;
  const xOf = (i: number) => (n === 1 ? width / 2 : 1 + (i / (n - 1)) * (width - 2));
  const yOf = (v: number) => (flat ? height / 2 : padY + innerH * (1 - (v - min) / (max - min)));
  const pts = vals.map((v, i) => ({ x: xOf(i), y: yOf(v) }));
  const seg = pts.map((p, i) => (i === 0 ? 'M' : 'L') + p.x.toFixed(2) + ' ' + p.y.toFixed(2)).join(' ');
  const area =
    n >= 2
      ? seg + ` L ${pts[n - 1].x.toFixed(2)} ${height} L ${pts[0].x.toFixed(2)} ${height} Z`
      : '';
  return {
    width, height,
    linePath: seg,
    areaPath: area,
    lastX: pts[n - 1].x,
    lastY: pts[n - 1].y,
    min, max, count: n,
  };
}

export interface SparklineProps {
  values: number[];
  /** viewBox 宽度，默认 220（CSS 拉伸铺满容器）。 */
  width?: number;
  /** viewBox 高度，默认 48。 */
  height?: number;
  color?: string;
}

/** 吞吐迷你走势图：折线 + 浅面积 + 末点标记，空数据显示「暂无数据」。 */
export function Sparkline({ values, width = 220, height = 48, color }: SparklineProps) {
  const model = useMemo(() => buildSparkModel(values, width, height), [values, width, height]);
  const stroke = color ?? PALETTE[useTheme()].sent;
  if (!model) {
    return (
      <div className="chart-empty spark-empty" role="status">
        暂无数据
      </div>
    );
  }
  return (
    <svg
      className="spark-svg"
      viewBox={`0 0 ${model.width} ${model.height}`}
      preserveAspectRatio="none"
      role="img"
      aria-label="吞吐走势"
    >
      {model.areaPath && <path d={model.areaPath} fill={stroke} fillOpacity={0.12} stroke="none" />}
      <path
        d={model.linePath}
        fill="none"
        stroke={stroke}
        strokeWidth={1.6}
        strokeLinejoin="round"
        strokeLinecap="round"
        vectorEffect="non-scaling-stroke"
      />
      <circle cx={model.lastX} cy={model.lastY} r={2.4} fill={stroke} />
    </svg>
  );
}

export interface ChannelBarProps {
  sent: number;
  dead: number;
  /** viewBox 宽度，默认 120。 */
  width?: number;
}

/** 渠道迷你条形：sent / dead 双行对比，共享同一比例尺（max(sent, dead, 1)）。 */
export function ChannelBar({ sent, dead, width = 120 }: ChannelBarProps) {
  const c = PALETTE[useTheme()];
  const max = Math.max(sent, dead, 1);
  const h = 16;
  const barH = 5;
  const wSent = (sent / max) * width;
  const wDead = (dead / max) * width;
  return (
    <svg
      className="mini-bar"
      viewBox={`0 0 ${width} ${h}`}
      preserveAspectRatio="xMinYMid meet"
      role="img"
      aria-label={`发送 ${sent}，死信 ${dead}`}
    >
      <title>{`发送 ${sent} / 死信 ${dead}`}</title>
      <rect x={0} y={1} width={width} height={barH} rx={2} fill={c.track} />
      <rect x={0} y={h - barH - 1} width={width} height={barH} rx={2} fill={c.track} />
      <rect x={0} y={1} width={wSent} height={barH} rx={2} fill={c.sent} fillOpacity={0.85} />
      <rect x={0} y={h - barH - 1} width={wDead} height={barH} rx={2} fill={c.dead} fillOpacity={0.85} />
    </svg>
  );
}

export interface ChartLegendProps {
  items?: { color: string; label: string }[];
}

/** 图例小色块（默认三条系列）。 */
export function ChartLegend({ items }: ChartLegendProps) {
  const list = items ?? [
    { color: SERIES.sent, label: '发送' },
    { color: SERIES.retried, label: '重试' },
    { color: SERIES.dead, label: '死信' },
  ];
  return (
    <span className="chart-legend">
      {list.map((it) => (
        <span className="chart-legend-item" key={it.label}>
          <i style={{ background: it.color }} />
          {it.label}
        </span>
      ))}
    </span>
  );
}
