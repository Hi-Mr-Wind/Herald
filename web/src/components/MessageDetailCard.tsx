import type { MessageDetail } from '../api/types';
import { fmtTime, pillClass, pretty } from '../lib/util';

/** 消息明细卡片：状态 + 投递列表 + 折叠的尝试日志（发通知 / 消息查询共用）。 */
export default function MessageDetailCard({ detail }: { detail: MessageDetail }) {
  return (
    <div className="card">
      <h2>
        消息 <code>{detail.id}</code> <span className={'pill ' + pillClass(detail.status)}>{detail.status}</span>
      </h2>
      <div className="kv">
        <span className="k">路由</span>
        <span>{detail.route_id}</span>
        <span className="k">优先级</span>
        <span>{detail.priority}</span>
        <span className="k">幂等键</span>
        <span>{detail.idempotency_key || '—'}</span>
        <span className="k">创建时间</span>
        <span>{fmtTime(detail.created_at)}</span>
        <span className="k">更新时间</span>
        <span>{fmtTime(detail.updated_at)}</span>
      </div>
      {detail.targets && detail.targets.length > 0 && (
        <div className="muted">targets：{detail.targets.map((t) => `${t.kind}:${t.id}`).join('、')}</div>
      )}
      <label>payload</label>
      <pre className="out">{pretty(detail.payload)}</pre>
      {detail.variables && Object.keys(detail.variables).length > 0 && (
        <>
          <label>variables</label>
          <pre className="out">{pretty(detail.variables)}</pre>
        </>
      )}
      <h2>投递（{detail.deliveries.length}）</h2>
      {detail.deliveries.length === 0 ? (
        <div className="muted">暂无投递记录</div>
      ) : (
        <table>
          <thead>
            <tr>
              <th>渠道</th>
              <th>插件</th>
              <th>状态</th>
              <th>尝试次数</th>
              <th>external_id</th>
              <th>错误</th>
              <th>尝试日志</th>
            </tr>
          </thead>
          <tbody>
            {detail.deliveries.map((d) => (
              <tr key={d.id}>
                <td>{d.channel_id}</td>
                <td className="muted">{d.provider_id}</td>
                <td>
                  <span className={'pill ' + pillClass(d.status)}>{d.status}</span>
                </td>
                <td>
                  {d.attempts}/{d.max_attempts}
                </td>
                <td>
                  <code>{d.external_id || '—'}</code>
                </td>
                <td className="err">{d.last_error || '—'}</td>
                <td>
                  {d.attempt_logs.length === 0 ? (
                    <span className="muted">无</span>
                  ) : (
                    <details>
                      <summary>{d.attempt_logs.length} 次尝试</summary>
                      <ul className="attempt-list">
                        {d.attempt_logs.map((a) => (
                          <li key={a.attempt}>
                            <span className={'pill ' + (a.ok ? 'ok' : 'bad')}>
                              #{a.attempt} {a.ok ? '成功' : '失败'}
                            </span>{' '}
                            <span className="muted">
                              {fmtTime(a.started_at)} → {fmtTime(a.finished_at)}
                              {a.retryable ? '（可重试）' : ''}
                            </span>
                            {a.error ? <span className="err"> {a.error}</span> : null}
                            {a.external_id ? <code> {a.external_id}</code> : null}
                          </li>
                        ))}
                      </ul>
                    </details>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  );
}
