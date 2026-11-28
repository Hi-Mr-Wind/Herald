import { useCallback, useEffect, useState } from 'react';
import { api } from '../api/client';
import type { AuditRecord } from '../api/types';
import { useInterval } from '../lib/hooks';
import { errOf, fmtTime } from '../lib/util';
import Pager, { parsePaged } from '../components/Pager';

const AUTO_REFRESH_MS = 30_000;

/** 动作 → 中文映射（未收录的动作原样展示）。 */
const ACTION_LABELS: Record<string, string> = {
  'channel.create': '创建渠道',
  'channel.update': '更新渠道',
  'channel.delete': '删除渠道',
  'route.create': '创建路由',
  'route.update': '更新路由',
  'route.delete': '删除路由',
  'plugin.install': '安装插件',
  'plugin.uninstall': '卸载插件',
  'notify.send': '发送通知',
  'message.replay': '重放死信',
};

function actionLabel(action: string): string {
  return ACTION_LABELS[action] ?? action;
}

/** 审计日志：服务端分页（limit/offset + total）+ 动作筛选（作用于当前页）+ 手动/自动刷新。 */
export default function Audit() {
  const [records, setRecords] = useState<AuditRecord[]>([]);
  const [total, setTotal] = useState<number | null>(null);
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(20);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [actionFilter, setActionFilter] = useState('');
  const [auto, setAuto] = useState(false);
  const [lastRefresh, setLastRefresh] = useState('');

  const load = useCallback(async () => {
    setLoading(true);
    setError('');
    try {
      const offset = (page - 1) * pageSize;
      const raw = await api.get<unknown>(
        '/v1/admin/audit?limit=' + pageSize + '&offset=' + offset,
      );
      // 容错：裸数组（旧）或 {items,total,limit,offset}（新）均兼容
      const { items, total: t } = parsePaged<AuditRecord>(raw, offset, pageSize);
      setRecords(items);
      setTotal(t);
      setLastRefresh(fmtTime(new Date().toISOString()));
    } catch (e) {
      setError(errOf(e));
    } finally {
      setLoading(false);
    }
  }, [page, pageSize]);

  useEffect(() => {
    void load();
  }, [load]);

  useInterval(() => void load(), auto ? AUTO_REFRESH_MS : null);

  // 动作下拉选项：从当前页记录去重（服务端无动作过滤，筛选仅作用于当前页）
  const actions: string[] = [];
  for (const r of records) {
    if (!actions.includes(r.action)) actions.push(r.action);
  }
  const shown = actionFilter ? records.filter((r) => r.action === actionFilter) : records;

  return (
    <div>
      <div className="page-title">
        审计日志<small>管理操作记录，新→旧</small>
      </div>

      <div className="card">
        <div className="toolbar">
          <select value={actionFilter} onChange={(e) => setActionFilter(e.target.value)}>
            <option value="">全部动作</option>
            {actions.map((a) => (
              <option key={a} value={a}>
                {actionLabel(a) === a ? a : actionLabel(a) + '（' + a + '）'}
              </option>
            ))}
          </select>
          <button onClick={() => void load()}>刷新</button>
          <label style={{ margin: 0 }}>
            <input type="checkbox" checked={auto} onChange={(e) => setAuto(e.target.checked)} /> 自动刷新（30
            秒）
          </label>
          <div className="spacer" />
          <span className="muted">上次刷新 {lastRefresh || '—'}</span>
          <span className="muted">
            共 {total ?? records.length} 条
            {actionFilter ? `，当前页筛选后 ${shown.length} 条` : ''}
          </span>
        </div>

        {error && (
          <div className="msg">
            <span className="pill bad">{error}</span>
          </div>
        )}

        {shown.length === 0 ? (
          <div className="muted">
            {loading ? '加载中…' : actionFilter ? '当前页没有该动作的记录（筛选仅作用于当前页）' : '暂无审计记录'}
          </div>
        ) : (
          <table>
            <thead>
              <tr>
                <th>时间</th>
                <th>操作者</th>
                <th>动作</th>
                <th>对象</th>
                <th>详情</th>
              </tr>
            </thead>
            <tbody>
              {shown.map((a) => (
                <tr key={a.id}>
                  <td className="muted">{fmtTime(a.at)}</td>
                  <td>{a.actor}</td>
                  <td>
                    <span className="pill info">{actionLabel(a.action)}</span>
                    {actionLabel(a.action) !== a.action && (
                      <span className="muted"> {a.action}</span>
                    )}
                  </td>
                  <td>
                    <code>
                      {a.target_type}
                      {a.target_id ? '/' + a.target_id : ''}
                    </code>
                  </td>
                  <td>{a.detail || <span className="muted">—</span>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}

        <Pager
          page={page}
          limit={pageSize}
          total={total}
          onChange={setPage}
          onLimitChange={(n) => {
            setPageSize(n);
            setPage(1);
          }}
          limitOptions={[20, 50]}
        />
      </div>
    </div>
  );
}
