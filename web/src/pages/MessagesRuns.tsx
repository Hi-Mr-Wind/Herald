import { useCallback, useEffect, useState } from 'react';
import { Link } from 'react-router-dom';
import { api } from '../api/client';
import type { Route, Run, RunDetail } from '../api/types';
import Pager, { parsePaged } from '../components/Pager';
import { errOf, fmtTime, pillClass, pretty } from '../lib/util';

/** 一次拉取的运行窗口（后端 /runs 暂只支持 limit，无 offset/total，窗口内客户端分页）。 */
const RUNS_WINDOW = 200;
const PAGE_SIZE_OPTIONS = [20, 50];

/** 工作流运行：查看工作流路由的执行历史与节点明细；消息投递见「消息历史」。 */
export default function MessagesRuns() {
  // —— 路由下拉：只列带工作流的路由 ——
  const [routes, setRoutes] = useState<Route[]>([]);
  const [routeId, setRouteId] = useState('');
  const [routesLoading, setRoutesLoading] = useState(true);
  const [routesError, setRoutesError] = useState('');

  // —— 运行列表 ——
  const [runs, setRuns] = useState<Run[]>([]);
  const [runsLoading, setRunsLoading] = useState(false);
  const [runsError, setRunsError] = useState('');
  const [lastRefresh, setLastRefresh] = useState('');
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(PAGE_SIZE_OPTIONS[0]);

  // —— 运行明细（节点执行） ——
  const [runDetail, setRunDetail] = useState<RunDetail | null>(null);
  const [runLoading, setRunLoading] = useState(false);
  const [runError, setRunError] = useState('');

  useEffect(() => {
    let alive = true;
    (async () => {
      try {
        const rs = await api.get<Route[]>('/v1/admin/routes');
        const wf = rs.filter((r) => Boolean(r.workflow));
        if (!alive) return;
        setRoutes(wf);
        setRouteId((prev) => prev || (wf[0]?.id ?? ''));
        setRoutesError('');
      } catch (e) {
        if (alive) setRoutesError(errOf(e));
      } finally {
        if (alive) setRoutesLoading(false);
      }
    })();
    return () => {
      alive = false;
    };
  }, []);

  const loadRuns = useCallback(async (rid: string) => {
    if (!rid) {
      setRuns([]);
      return;
    }
    setRunsLoading(true);
    setRunsError('');
    try {
      const raw = await api.get<unknown>(
        '/v1/admin/routes/' + encodeURIComponent(rid) + '/runs?limit=' + RUNS_WINDOW,
      );
      // 容错解析：裸数组或 {items,total} 均可
      const { items } = parsePaged<Run>(raw, 0, RUNS_WINDOW);
      setRuns(items);
      setLastRefresh(fmtTime(new Date().toISOString()));
    } catch (e) {
      setRuns([]);
      setRunsError(errOf(e));
    } finally {
      setRunsLoading(false);
    }
  }, []);

  // 切换路由 → 回到第 1 页并重拉；收起明细
  useEffect(() => {
    setPage(1);
    setRunDetail(null);
    setRunError('');
    void loadRuns(routeId);
  }, [routeId, loadRuns]);

  const openRun = useCallback(async (rid: string) => {
    setRunLoading(true);
    setRunError('');
    try {
      const d = await api.get<RunDetail>('/v1/admin/runs/' + encodeURIComponent(rid));
      setRunDetail(d);
    } catch (e) {
      setRunDetail(null);
      setRunError(errOf(e));
    } finally {
      setRunLoading(false);
    }
  }, []);

  // 窗口内客户端分页
  const pageItems = runs.slice((page - 1) * pageSize, page * pageSize);

  return (
    <div>
      <div className="page-title">
        工作流运行
        <small>
          查看工作流路由的执行历史与节点明细；消息投递见 <Link to="/history">消息历史</Link>
        </small>
      </div>

      <div className="card">
        <h2>运行列表</h2>
        <div className="toolbar">
          <select
            value={routeId}
            onChange={(e) => setRouteId(e.target.value)}
            disabled={routes.length === 0}
          >
            {routes.length === 0 && <option value="">（暂无带工作流的路由）</option>}
            {routes.map((r) => (
              <option key={r.id} value={r.id}>
                {r.id}（{r.name}）
              </option>
            ))}
          </select>
          <button onClick={() => void loadRuns(routeId)} disabled={!routeId}>
            刷新
          </button>
          <div className="spacer" />
          <span className="muted">上次刷新 {lastRefresh || '—'}</span>
          <span className="muted">
            {routesLoading
              ? '加载路由…'
              : runs.length >= RUNS_WINDOW
                ? `仅显示最近 ${RUNS_WINDOW} 条运行`
                : `共 ${runs.length} 条运行`}
          </span>
        </div>

        {routesError && (
          <div className="msg">
            <span className="pill bad">{routesError}</span>
          </div>
        )}
        {runsError && (
          <div className="msg">
            <span className="pill bad">{runsError}</span>
          </div>
        )}

        {routes.length === 0 && !routesLoading ? (
          <div className="muted">
            暂无带工作流的路由——在「路由」页为路由绑定工作流后，运行记录会显示在这里。
          </div>
        ) : pageItems.length === 0 ? (
          <div className="muted">{runsLoading ? '加载中…' : '该路由暂无运行记录'}</div>
        ) : (
          <table>
            <thead>
              <tr>
                <th>ID</th>
                <th>状态</th>
                <th>错误</th>
                <th>时间</th>
              </tr>
            </thead>
            <tbody>
              {pageItems.map((r) => (
                <tr key={r.id} className="clickable" onClick={() => void openRun(r.id)}>
                  <td>
                    <code>{r.id}</code>
                  </td>
                  <td>
                    <span className={'pill ' + pillClass(r.status)}>{r.status}</span>
                  </td>
                  <td className="err">{r.error || '—'}</td>
                  <td className="muted">{fmtTime(r.created_at)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}

        {runs.length > 0 && (
          <Pager
            page={page}
            limit={pageSize}
            total={runs.length}
            onChange={setPage}
            onLimitChange={(n) => {
              setPageSize(n);
              setPage(1);
            }}
            limitOptions={PAGE_SIZE_OPTIONS}
          />
        )}
      </div>

      {runLoading && (
        <div className="msg">
          <span className="pill info">加载运行详情…</span>
        </div>
      )}
      {runError && (
        <div className="msg">
          <span className="pill bad">{runError}</span>
        </div>
      )}
      {runDetail && (
        <div className="card">
          <h2>
            运行 <code>{runDetail.run.id}</code>{' '}
            <span className={'pill ' + pillClass(runDetail.run.status)}>{runDetail.run.status}</span>
          </h2>
          <div className="kv">
            <span className="k">路由</span>
            <span>{runDetail.run.route_id}</span>
            <span className="k">消息</span>
            <span>{runDetail.run.message_id}</span>
            <span className="k">创建时间</span>
            <span>{fmtTime(runDetail.run.created_at)}</span>
            <span className="k">更新时间</span>
            <span>{fmtTime(runDetail.run.updated_at)}</span>
            {runDetail.run.wake_at && (
              <>
                <span className="k">唤醒时间</span>
                <span>{fmtTime(runDetail.run.wake_at)}</span>
              </>
            )}
            {runDetail.run.error && (
              <>
                <span className="k">错误</span>
                <span className="err">{runDetail.run.error}</span>
              </>
            )}
          </div>
          {runDetail.run.input !== undefined && (
            <>
              <label>input</label>
              <pre className="out">{pretty(runDetail.run.input)}</pre>
            </>
          )}
          <h2>节点（{runDetail.nodes.length}）</h2>
          {runDetail.nodes.length === 0 ? (
            <div className="muted">暂无节点执行记录</div>
          ) : (
            <table>
              <thead>
                <tr>
                  <th>节点</th>
                  <th>状态</th>
                  <th>迭代</th>
                  <th>输出</th>
                  <th>错误</th>
                </tr>
              </thead>
              <tbody>
                {runDetail.nodes.map((n, i) => (
                  <tr key={n.node_id + '-' + i}>
                    <td>
                      <code>{n.node_id}</code>
                    </td>
                    <td>
                      <span className={'pill ' + pillClass(n.status)}>{n.status}</span>
                    </td>
                    <td>{n.iteration}</td>
                    <td>
                      {n.output !== undefined ? (
                        <pre className="out">{pretty(n.output)}</pre>
                      ) : (
                        <span className="muted">—</span>
                      )}
                    </td>
                    <td className="err">{n.error || '—'}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
      )}
    </div>
  );
}
