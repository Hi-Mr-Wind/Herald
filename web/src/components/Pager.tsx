// 通用分页条：上一页/下一页 + 页码 + 总数，复用于消息历史 / 死信 / 审计 / 运行等列表页。
import './pager.css';

export interface PagerProps {
  /** 当前页码，从 1 开始。 */
  page: number;
  /** 每页条数。 */
  limit: number;
  /** 总条数；null = 后端未返回总数（退化为上一页/下一页 + 当前页码）。 */
  total: number | null;
  /** 翻页回调，参数为新的页码（从 1 开始）。 */
  onChange: (page: number) => void;
  /** 切换每页条数回调；不传则不显示每页条数选择器。 */
  onLimitChange?: (limit: number) => void;
  /** 每页条数档位，默认 [20, 50]。 */
  limitOptions?: number[];
}

export interface PagedResult<T> {
  items: T[];
  /** 总条数；null = 未知（当前页是满页，后面可能还有）。 */
  total: number | null;
}

/**
 * 容错解析分页响应：裸数组或 {items,total,limit,offset} 对象均可。
 * 裸数组 / 未带 total 时按「不足一页即末页」推断总数，满页则视为总数未知。
 */
export function parsePaged<T>(raw: unknown, offset: number, limit: number): PagedResult<T> {
  let items: T[] | null = null;
  let total: number | null = null;
  if (Array.isArray(raw)) {
    items = raw as T[];
  } else if (raw && typeof raw === 'object') {
    const o = raw as { items?: unknown; total?: unknown };
    if (Array.isArray(o.items)) {
      items = o.items as T[];
      if (typeof o.total === 'number' && Number.isFinite(o.total)) total = o.total;
    }
  }
  if (!items) return { items: [], total: 0 };
  if (total == null && items.length < limit) total = offset + items.length;
  return { items, total };
}

/** 页码窗口：首页/末页恒显示，当前页 ±1，超过 7 页用 … 省略。 */
function pageWindow(page: number, pageCount: number): (number | 'gap')[] {
  if (pageCount <= 7) return Array.from({ length: pageCount }, (_, i) => i + 1);
  const want = new Set<number>([1, pageCount, page - 1, page, page + 1]);
  if (page <= 4) for (let i = 2; i <= 5; i++) want.add(i);
  if (page >= pageCount - 3) for (let i = pageCount - 4; i < pageCount; i++) want.add(i);
  const sorted = [...want].filter((n) => n >= 1 && n <= pageCount).sort((a, b) => a - b);
  const out: (number | 'gap')[] = [];
  let prev = 0;
  for (const n of sorted) {
    if (prev && n - prev > 1) out.push('gap');
    out.push(n);
    prev = n;
  }
  return out;
}

export default function Pager({
  page,
  limit,
  total,
  onChange,
  onLimitChange,
  limitOptions = [20, 50],
}: PagerProps) {
  const pageCount = total != null ? Math.max(1, Math.ceil(total / limit)) : null;

  return (
    <div className="pager">
      <span className="pager-count">
        {total != null ? (
          <>
            共 <b>{total}</b> 条 · {pageCount} 页
          </>
        ) : (
          <>
            第 <b>{page}</b> 页 · 总数未知
          </>
        )}
      </span>
      {onLimitChange && (
        <label className="pager-limit">
          每页
          <select
            aria-label="每页条数"
            value={limit}
            onChange={(e) => onLimitChange(Number(e.target.value))}
          >
            {limitOptions.map((n) => (
              <option key={n} value={n}>
                {n}
              </option>
            ))}
          </select>
        </label>
      )}
      <div className="pager-btns">
        <button disabled={page <= 1} onClick={() => onChange(page - 1)}>
          上一页
        </button>
        {pageCount != null ? (
          pageWindow(page, pageCount).map((p, i) =>
            p === 'gap' ? (
              <span key={'gap' + i} className="pager-gap">
                …
              </span>
            ) : (
              <button
                key={p}
                className={p === page ? 'active' : ''}
                aria-current={p === page ? 'page' : undefined}
                onClick={() => onChange(p)}
              >
                {p}
              </button>
            ),
          )
        ) : (
          <span className="pager-cur">{page}</span>
        )}
        <button disabled={pageCount != null && page >= pageCount} onClick={() => onChange(page + 1)}>
          下一页
        </button>
      </div>
    </div>
  );
}
