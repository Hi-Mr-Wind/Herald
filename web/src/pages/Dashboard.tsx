// 概览（工程仪表盘）：KPI ×6 / 投递趋势 + 吞吐 / 系统资源（当前值 + 资源曲线） / 渠道健康 / 折叠区（系统状态 · 原始指标）。
// 指标源 GET /v1/admin/metrics/summary?window=1h|24h|7d，15 秒自动刷新；切换窗口重查并重置节拍。
// b-perf 并行任务新增字段（queue_depth / oldest_pending_seconds / throughput_per_min）可能晚于前端上线；
// b-sys 并行任务新增字段（sys / sys_history）同理：这里在本页以可选字段声明（不改 api/types.ts 契约），
// 缺失时对应面板显示占位并注明降级，不影响其余指标，后端上线后自动点亮。
import { useCallback, useEffect, useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { api } from '../api/client';
import type { Channel, ChannelHealth, MetricsSummary, PluginInfo, Route } from '../api/types';
import { errOf, fmtTime } from '../lib/util';
import { ChannelBar, ChartLegend, ResourceChart, SYS_SERIES, Sparkline, TrendChart } from '../components/charts';
import type { SysHistoryPoint } from '../components/charts';

type WindowKey = '30m'| '1h' | '24h' | '7d';

const WINDOW_OPTIONS: { key: WindowKey; label: string; short: string }[] = [
  { key: '30m', label: '近 半 小时', short: '30m' },
  { key: '1h', label: '近 1 小时', short: '1h' },
  { key: '24h', label: '近 24 小时', short: '24h' },
  { key: '7d', label: '近 7 天', short: '7d' },
];

/** 窗口分钟数（窗口均值 = 窗口发送量 / 分钟数）。 */
const WINDOW_MINUTES: Record<WindowKey, number> = { '30m':30,'1h': 60, '24h': 60 * 24, '7d': 60 * 24 * 7 };

/** 最老待发告警阈值（秒）：超过 5 分钟转警示色。 */
const AGE_WARN_SEC = 300;

/** 系统资源警示阈值（经验阈值）：协程数 > 200 或堆内存（活跃/系统）> 1GB 转警示色。 */
const GOR_WARN = 200;
const HEAP_WARN_MB = 1024;

/** b-perf 字段未上线时的降级说明。 */
const NA_TEXT = '字段暂未提供';

/** b-perf 并行交付的性能字段（可选；未上线时优雅降级）。 */
interface PerfFields {
  queue_depth?: number;
  oldest_pending_seconds?: number;
  throughput_per_min?: number;
}

/** b-sys 并行交付的运行时系统指标（可选；未上线时逐字段优雅降级）。 */
interface SysInfo {
  heap_alloc_mb?: number;
  heap_sys_mb?: number;
  heap_objects?: number;
  goroutines?: number;
  gc_count?: number;
  gc_total_pause_ms?: number;
  last_gc_unix?: number;
}

/** b-sys 并行交付的系统资源字段（可选；未上线时优雅降级）。 */
interface SysFields {
  sys?: SysInfo;
  sys_history?: SysHistoryPoint[];
}
type MetricsSummaryEx = MetricsSummary & PerfFields & SysFields;

/** 熔断最近结果 → 文案 + 样式（不用符号修饰）。 */
function outcomeView(o?: string): { text: string; cls: string } {
  if (!o) return { text: '暂无记录', cls: 'muted' };
  if (o === 'success') return { text: '成功', cls: 'pill ok' };
  if (o === 'failure') return { text: '失败', cls: 'pill bad' };
  return { text: o, cls: 'pill info' };
}

const hasNum = (v: number | undefined): v is number => v !== undefined && Number.isFinite(v);

function fmtCount(n: number | undefined): string {
  if (!hasNum(n)) return '—';
  return Math.round(n).toLocaleString('zh-CN');
}

/** 成功率：兼容 0..1 与 0..100 两种后端口径。 */
function fmtRate(r: number | undefined): string {
  if (!hasNum(r)) return '—';
  const pct = r <= 1 ? r * 100 : r;
  return pct.toFixed(1) + '%';
}

function fmtMs(v: number | undefined): string {
  if (!hasNum(v)) return '—';
  return Math.round(v).toLocaleString('zh-CN');
}

/** 每分钟吞吐：≥100 取整，否则保留一位小数。 */
function fmtPerMin(v: number | undefined): string {
  if (!hasNum(v)) return '—';
  const r = v >= 100 ? Math.round(v) : Math.round(v * 10) / 10;
  return r.toLocaleString('zh-CN');
}

/** 秒 → 可读时长：45 秒 / 3 分 12 秒 / 2 小时 5 分 / 3 天 4 小时。 */
function fmtAge(sec: number | undefined): string {
  if (!hasNum(sec) || sec < 0) return '—';
  const s = Math.floor(sec);
  if (s < 60) return `${s} 秒`;
  const m = Math.floor(s / 60);
  if (m < 60) return s % 60 > 0 ? `${m} 分 ${s % 60} 秒` : `${m} 分`;
  const h = Math.floor(m / 60);
  if (h < 24) return m % 60 > 0 ? `${h} 小时 ${m % 60} 分` : `${h} 小时`;
  const d = Math.floor(h / 24);
  return h % 24 > 0 ? `${d} 天 ${h % 24} 小时` : `${d} 天`;
}

/** 保留 N 位小数的数值（MB / ms）；非数显示「—」。 */
function fmtDec(v: number | undefined, digits = 1): string {
  if (!hasNum(v)) return '—';
  return v.toFixed(digits);
}

/** Unix 秒 → 相对时间：12 秒前 / 5 分钟前 / 3 小时前 / 2 天前。 */
function fmtAgo(unixSec: number): string {
  const s = Math.max(0, Math.floor(Date.now() / 1000 - unixSec));
  if (s < 60) return `${s} 秒前`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m} 分钟前`;
  const h = Math.floor(m / 60);
  if (h < 24) return `${h} 小时前`;
  return `${Math.floor(h / 24)} 天前`;
}

/** GC 最近一次 → 副文案：最近 GC 12 秒前 / 未发生 / 字段暂未提供。 */
function gcSub(count: number | undefined, lastGcUnix: number | undefined): string {
  if (hasNum(lastGcUnix) && lastGcUnix > 0) return `最近 GC ${fmtAgo(lastGcUnix)}`;
  if (hasNum(count) && count === 0) return '未发生';
  return NA_TEXT;
}

interface Kpi {
  label: string;
  value: string;
  unit?: string;
  sub: string;
  tag?: string;
  state?: 'ok' | 'warn' | 'na';
  href?: string;
}

export default function Dashboard() {
  const navigate = useNavigate();
  const [health, setHealth] = useState<ChannelHealth[]>([]);
  const [channels, setChannels] = useState<Channel[]>([]);
  const [routes, setRoutes] = useState<Route[]>([]);
  const [plugins, setPlugins] = useState<PluginInfo[]>([]);
  const [summary, setSummary] = useState<MetricsSummaryEx | null>(null);
  const [summaryErr, setSummaryErr] = useState('');
  const [metrics, setMetrics] = useState('');
  const [metricsErr, setMetricsErr] = useState('');
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(true);
  const [win, setWin] = useState<WindowKey>('24h');
  const [lastRefresh, setLastRefresh] = useState('');

  // 系统状态与健康（核心数据）
  const loadCore = useCallback(async (silent: boolean) => {
    if (!silent) setLoading(true);
    try {
      const [h, c, r, p] = await Promise.all([
        api.get<ChannelHealth[]>('/v1/admin/health'),
        api.get<Channel[]>('/v1/admin/channels'),
        api.get<Route[]>('/v1/admin/routes'),
        api.get<PluginInfo[]>('/v1/admin/plugins'),
      ]);
      setHealth(h);
      setChannels(c);
      setRoutes(r);
      setPlugins(p);
      setError('');
    } catch (e) {
      setError(errOf(e));
    } finally {
      if (!silent) setLoading(false);
    }
  }, []);

  // 指标汇总（窗口维度）
  const loadSummary = useCallback(async () => {
    try {
      const s = await api.get<MetricsSummaryEx>('/v1/admin/metrics/summary?window=' + win);
      setSummary(s);
      setSummaryErr('');
    } catch (e) {
      setSummary(null);
      setSummaryErr(errOf(e));
    }
  }, [win]);

  // 原始 Prometheus 文本（排查用，可折叠）
  const loadRaw = useCallback(async () => {
    try {
      const text = await api.text('/metrics');
      const lines = text.split(/\r?\n/).filter((l) => l.startsWith('herald_'));
      setMetrics(lines.join('\n'));
      setMetricsErr('');
    } catch (e) {
      setMetricsErr(errOf(e));
    }
  }, []);

  // 15 秒自动刷新；窗口切换时计时器随 effect 重建，先重查再恢复节拍
  useEffect(() => {
    const refresh = async (silent: boolean) => {
      await Promise.all([loadCore(silent), loadSummary(), loadRaw()]);
      setLastRefresh(fmtTime(new Date().toISOString()));
    };
    void refresh(false);
    const timer = window.setInterval(() => void refresh(true), 15000);
    return () => window.clearInterval(timer);
  }, [loadCore, loadSummary, loadRaw]);

  const breakingList = useMemo(() => health.filter((h) => h.breaker.state !== 'closed'), [health]);
  const breaking = breakingList.length;
  const rowById = useMemo(() => {
    const m = new Map<string, MetricsSummary['channels'][number]>();
    for (const row of summary?.channels ?? []) m.set(row.channel_id, row);
    return m;
  }, [summary]);
  const winLabel = WINDOW_OPTIONS.find((w) => w.key === win)?.label ?? '';
  const winShort = WINDOW_OPTIONS.find((w) => w.key === win)?.short ?? '';

  // —— b-perf 性能字段（缺失即降级） ——
  const qDepth = summary?.queue_depth;
  const oldest = summary?.oldest_pending_seconds;
  const tp = summary?.throughput_per_min;
  const ageWarn = hasNum(oldest) && oldest > AGE_WARN_SEC;

  // —— b-sys 系统资源字段（缺失即降级） ——
  const sys = summary?.sys;
  const heapAlloc = sys?.heap_alloc_mb;
  const heapSysMb = sys?.heap_sys_mb;
  const heapObjects = sys?.heap_objects;
  const goroutines = sys?.goroutines;
  const gcCount = sys?.gc_count;
  const gcPause = sys?.gc_total_pause_ms;

  // 系统资源当前值（2×3 小网格）：活跃堆 / 系统内存 / 堆对象数 / 协程数 / GC 次数 / GC 累计暂停
  const sysCells: Kpi[] = summary
    ? [
        {
          label: '活跃堆',
          value: fmtDec(heapAlloc),
          unit: 'MB',
          sub: hasNum(heapAlloc)
            ? heapAlloc > HEAP_WARN_MB
              ? `超过 ${HEAP_WARN_MB} MB 阈值`
              : `${HEAP_WARN_MB} MB 阈值内`
            : NA_TEXT,
          state: hasNum(heapAlloc) ? (heapAlloc > HEAP_WARN_MB ? 'warn' : undefined) : 'na',
        },
        {
          label: '系统内存',
          value: fmtDec(heapSysMb),
          unit: 'MB',
          sub: hasNum(heapSysMb) ? '堆向系统申请的内存' : NA_TEXT,
          state: hasNum(heapSysMb) ? (heapSysMb > HEAP_WARN_MB ? 'warn' : undefined) : 'na',
        },
        {
          label: '堆对象数',
          value: fmtCount(heapObjects),
          unit: '个',
          sub: hasNum(heapObjects) ? '堆中活动对象数量' : NA_TEXT,
          state: hasNum(heapObjects) ? undefined : 'na',
        },
        {
          label: '协程数',
          value: fmtCount(goroutines),
          unit: '',
          sub: hasNum(goroutines)
            ? goroutines > GOR_WARN
              ? `超过 ${GOR_WARN} 阈值`
              : `${GOR_WARN} 阈值内`
            : NA_TEXT,
          state: hasNum(goroutines) ? (goroutines > GOR_WARN ? 'warn' : undefined) : 'na',
        },
        {
          label: 'GC 次数',
          value: fmtCount(gcCount),
          unit: '次',
          sub: hasNum(gcCount) ? gcSub(gcCount, sys?.last_gc_unix) : NA_TEXT,
          state: hasNum(gcCount) ? undefined : 'na',
        },
        {
          label: 'GC 累计暂停',
          value: fmtDec(gcPause),
          unit: 'ms',
          sub: hasNum(gcPause)
            ? hasNum(gcCount) && gcCount > 0
              ? `平均 ${fmtDec(gcPause / gcCount, 2)} ms`
              : 'GC 停顿累计'
            : NA_TEXT,
          state: hasNum(gcPause) ? undefined : 'na',
        },
      ]
    : ['活跃堆', '系统内存', '堆对象数', '协程数', 'GC 次数', 'GC 累计暂停'].map((label) => ({
        label,
        value: '—',
        unit: '',
        sub: loading ? '加载中…' : '指标数据不可用',
        state: 'na' as const,
      }));

  const kpis: Kpi[] = summary
    ? [
        {
          label: '发送量',
          value: fmtCount(summary.totals.sent),
          unit: '条',
          sub: `重试 ${fmtCount(summary.totals.retried)} · 抑制 ${fmtCount(summary.totals.suppressed)}`,
          tag: `窗口 ${winShort}`,
        },
        {
          label: '成功率',
          value: fmtRate(summary.success_rate),
          unit: '',
          sub: `死信 ${fmtCount(summary.totals.dead)} 条`,
          tag: `窗口 ${winShort}`,
        },
        {
          label: '平均延迟',
          value: fmtMs(summary.avg_latency_ms),
          unit: 'ms',
          sub: `${winLabel}均值`,
          tag: `窗口 ${winShort}`,
        },
        {
          label: '死信数',
          value: fmtCount(summary.totals.dead),
          unit: '条',
          sub: summary.totals.sent > 0 ? `占发送 ${((summary.totals.dead / summary.totals.sent) * 100).toFixed(1)}%` : '暂无发送',
          tag: `窗口 ${winShort}`,
        },
        {
          label: '积压队列',
          value: hasNum(qDepth) ? fmtCount(qDepth) : '—',
          unit: '条',
          sub: hasNum(qDepth) ? (qDepth > 0 ? '待投递积压 · 点击看明细' : '无待投递积压') : NA_TEXT,
          tag: '实时',
          state: hasNum(qDepth) ? (ageWarn ? 'warn' : qDepth > 0 ? undefined : 'ok') : 'na',
          href: '/history?tab=backlog',
        },
        {
          label: '最老待发',
          value: fmtAge(oldest),
          unit: '',
          sub: hasNum(oldest) ? (ageWarn ? `超过 ${AGE_WARN_SEC / 60} 分钟阈值` : `${AGE_WARN_SEC / 60} 分钟阈值内`) : NA_TEXT,
          tag: '实时',
          state: hasNum(oldest) ? (ageWarn ? 'warn' : 'ok') : 'na',
          href: '/history?tab=backlog',
        },
      ]
    : ['发送量', '成功率', '平均延迟', '死信数', '积压队列', '最老待发'].map((label) => ({
        label,
        value: '—',
        unit: '',
        sub: loading ? '加载中…' : '指标数据不可用',
        state: 'na' as const,
        href: undefined,
      }));

  // 吞吐面板：走势取桶内发送量；窗口均值按窗口发送量本地推算（不依赖新字段）
  const sparkValues = useMemo(() => (summary?.buckets ?? []).map((b) => b.sent), [summary]);
  const winAvgPerMin = summary ? summary.totals.sent / WINDOW_MINUTES[win] : undefined;

  return (
    <div>
      <div className="page-title">
        概览<small>投递指标、渠道健康与系统状态</small>
      </div>

      <div className="toolbar">
        <span className="muted">统计窗口</span>
        <select className="win-select" value={win} onChange={(e) => setWin(e.target.value as WindowKey)} aria-label="统计窗口">
          {WINDOW_OPTIONS.map((w) => (
            <option key={w.key} value={w.key}>
              {w.label}
            </option>
          ))}
        </select>
        <ChartLegend />
        <div className="spacer" />
        <span className="muted">上次刷新 {lastRefresh || '—'}</span>
        <span className="muted">每 15 秒自动刷新</span>
      </div>

      {error && (
        <div className="alert bad">
          <span>系统状态获取失败</span>
          <span>{error}</span>
        </div>
      )}
      {summaryErr && (
        <div className="alert warn">
          <span>指标接口暂不可用，保留占位并自动重试</span>
          <span>{summaryErr}</span>
        </div>
      )}

      {/* 1. KPI 行：发送量 / 成功率 / 平均延迟 / 死信数 / 积压队列 / 最老待发 */}
      <div className="kpi-grid">
        {kpis.map((k) => (
          <div
            className={'kpi' + (k.state ? ' kpi-' + k.state : '') + (k.href ? ' kpi-link' : '')}
            key={k.label}
            title={k.href ? '点击查看明细' : undefined}
            onClick={() => k.href && navigate(k.href)}
          >
            <div className="kpi-top">
              <span className="kpi-label">{k.label}</span>
              {k.tag && <span className="card-tag">{k.tag}</span>}
            </div>
            <div className="kpi-value">
              {k.value}
              {k.unit && <span className="kpi-unit">{k.unit}</span>}
            </div>
            <div className="kpi-sub">{k.sub}</div>
          </div>
        ))}
      </div>

      {/* 2. 投递趋势 + 吞吐面板 */}
      <div className="dash-row2">
        <div className="card">
          <div className="card-head">
            <h2>投递趋势</h2>
            <span className="card-sub">按时间桶聚合</span>
            <div className="spacer" />
            <ChartLegend />
            <span className="card-tag">{winLabel}</span>
          </div>
          {summaryErr ? (
            <div className="chart-empty">指标接口暂不可用，15 秒后自动重试</div>
          ) : (
            <TrendChart data={summary?.buckets ?? []} />
          )}
        </div>

        <div className="card">
          <div className="card-head">
            <h2>吞吐</h2>
            <span className="card-sub">throughput_per_min</span>
            <div className="spacer" />
            <span className="card-tag">实时</span>
          </div>
          <div className="tp-value">
            {fmtPerMin(tp)}
            <span className="kpi-unit">条/分</span>
          </div>
          <div className="tp-sub">{hasNum(tp) ? '当前投递吞吐（后端 1 分钟窗口）' : NA_TEXT}</div>
          <div className="tp-spark">
            <Sparkline values={sparkValues} />
          </div>
          <div className="tp-foot">
            <span className="muted">
              {winLabel}均值 <b>{fmtPerMin(winAvgPerMin)}</b> 条/分
            </span>
            <span className="muted">走势：窗口内发送量</span>
          </div>
        </div>
      </div>

      {/* 3. 系统资源：当前值 2×3 小网格 + 资源曲线（b-sys 字段缺失即降级） */}
      <div className="dash-row2" style={{ gridTemplateColumns: 'minmax(220px, 1fr) minmax(0, 2.2fr)' }}>
        <div className="card">
          <div className="card-head">
            <h2>系统资源</h2>
            <span className="card-sub">运行时当前值</span>
            <div className="spacer" />
            <span className="card-tag">实时</span>
          </div>
          <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 10 }}>
            {sysCells.map((k) => (
              <div className={'kpi' + (k.state ? ' kpi-' + k.state : '')} key={k.label}>
                <div className="kpi-top">
                  <span className="kpi-label">{k.label}</span>
                </div>
                <div className="kpi-value">
                  {k.value}
                  {k.unit && <span className="kpi-unit">{k.unit}</span>}
                </div>
                <div className="kpi-sub">{k.sub}</div>
              </div>
            ))}
          </div>
        </div>

        <div className="card">
          <div className="card-head">
            <h2>资源曲线</h2>
            <span className="card-sub">sys_history · 60 点</span>
            <div className="spacer" />
            <ChartLegend
              items={[
                { color: SYS_SERIES.heap, label: '堆内存（MB）' },
                { color: SYS_SERIES.gor, label: '协程数' },
              ]}
            />
            <span className="card-tag">实时</span>
          </div>
          {summaryErr ? (
            <div className="chart-empty">指标接口暂不可用，15 秒后自动重试</div>
          ) : summary && !summary.sys_history ? (
            <div className="chart-empty">{NA_TEXT}</div>
          ) : (
            <ResourceChart data={summary?.sys_history ?? []} />
          )}
        </div>
      </div>

      {/* 4. 渠道健康与投递 */}
      <div className="card">
        <div className="card-head">
          <h2>渠道健康</h2>
          <span className="card-sub">熔断状态与投递指标合并视图</span>
          <div className="spacer" />
          <span className="card-tag">窗口 {winShort}</span>
        </div>
        {health.length === 0 ? (
          <div className="chart-empty" role="status">
            {loading ? '加载中…' : '暂无渠道配置'}
          </div>
        ) : (
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th>渠道</th>
                  <th>插件</th>
                  <th>启用</th>
                  <th>熔断</th>
                  <th>连续失败</th>
                  <th>最近结果</th>
                  <th>投递量</th>
                  <th>成功率</th>
                  <th>平均延迟</th>
                </tr>
              </thead>
              <tbody>
                {health.map((h) => {
                  const st = h.breaker.state;
                  const cls = st === 'open' ? 'bad' : st === 'half-open' ? 'mid' : 'ok';
                  const label = st === 'open' ? '熔断中' : st === 'half-open' ? '半开' : '正常';
                  const outcome = outcomeView(h.breaker.last_outcome);
                  const row = rowById.get(h.channel_id);
                  return (
                    <tr key={h.channel_id}>
                      <td>
                        <code className="chan-id">{h.channel_id}</code>
                      </td>
                      <td>
                        <span className="badge plugin">{h.provider_id}</span>
                      </td>
                      <td>
                        {h.enabled ? <span className="pill ok">启用</span> : <span className="pill bad">禁用</span>}
                      </td>
                      <td>
                        <span className={'pill ' + cls}>{label}</span>
                      </td>
                      <td>
                        {h.breaker.consecutive_failures > 0 ? (
                          <b className="err">{h.breaker.consecutive_failures}</b>
                        ) : (
                          <span className="muted">0</span>
                        )}
                      </td>
                      <td>
                        <span className={outcome.cls}>{outcome.text}</span>
                      </td>
                      <td>
                        {row ? (
                          <div className="bar-cell">
                            <ChannelBar sent={row.sent} dead={row.dead} />
                            <span className="bar-num">
                              <b className="ok">{fmtCount(row.sent)}</b>
                              <span className="muted"> / </span>
                              <b className="err">{fmtCount(row.dead)}</b>
                            </span>
                          </div>
                        ) : (
                          <span className="muted">—</span>
                        )}
                      </td>
                      <td className="num">{row ? fmtRate(row.success_rate) : '—'}</td>
                      <td className="num">{row ? fmtMs(row.avg_latency_ms) + ' ms' : '—'}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>

      {/* 5. 折叠区：系统状态 + 原始指标 */}
      <div className="fold-grid">
        <div className="card">
          <details>
            <summary>系统状态</summary>
            <div className="fold-body">
              <div className="kv">
                <span className="k">渠道数</span>
                <span>{loading ? '…' : channels.length}</span>
                <span className="k">路由数</span>
                <span>{loading ? '…' : routes.length}</span>
                <span className="k">插件数</span>
                <span>{loading ? '…' : plugins.length}</span>
                <span className="k">熔断中</span>
                <span>{loading ? '…' : breaking > 0 ? <span className="pill mid">{breaking} 个</span> : <span className="pill ok">全部正常</span>}</span>
              </div>
              {breaking > 0 && (
                <div className="alert warn">
                  <span>存在熔断渠道，检查投递失败原因：{breakingList.map((h) => h.channel_id).join('、')}</span>
                </div>
              )}
              <div className="quick-row">
                <button onClick={() => navigate('/channels?new=1')}>新建渠道</button>
                <button onClick={() => navigate('/notify')}>发送通知</button>
                <button onClick={() => navigate('/workflow')}>编排工作流</button>
              </div>
            </div>
          </details>
        </div>

        <div className="card">
          <details>
            <summary>原始指标（herald_*）</summary>
            <div className="fold-body">
              {metricsErr ? (
                <div className="msg">
                  <span className="pill bad">指标不可用：{metricsErr}</span>
                </div>
              ) : metrics ? (
                <pre className="out">{metrics}</pre>
              ) : (
                <div className="muted">暂无 herald_* 指标输出</div>
              )}
            </div>
          </details>
        </div>
      </div>
    </div>
  );
}
