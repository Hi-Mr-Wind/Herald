// 干跑/运行结果表：每节点一行 —— 节点名、状态（执行/跳过/出错）、输出 JSON、would_send。
// 目标：一眼回答"这一步进去了什么、出来了什么"（输入看节点的「输入→输出」卡片与上游提示）。
import './flow.css';
import { statusLabel } from './content';
import { NodeIcon } from './icons';
import { statusClass } from './types';

export type RunResultRow = {
  id: string;
  /** 显示名（name 或 id）。 */
  title: string;
  nodeType: string;
  /** 原始状态：succeeded/skipped/failed/waiting/… */
  status: string;
  outputText?: string;
  error?: string;
  wouldSend?: string[];
  /** 干跑注入的模拟结果：fail/success（空=真实推演）。 */
  simulated?: string;
};

export type RunResultsProps = {
  /** 面板标题（干跑结果 / 运行结果）。 */
  title: string;
  rows: RunResultRow[];
  pickedId?: string | null;
  onPick?: (id: string) => void;
};

export default function RunResults({ title, rows, pickedId, onPick }: RunResultsProps) {
  if (rows.length === 0) return null;
  return (
    <div className="card run-results">
      <h2>{title}</h2>
      <table>
        <thead>
          <tr>
            <th>节点</th>
            <th>状态</th>
            <th>输出 JSON</th>
            <th>would_send</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => {
            return (
              <tr
                key={r.id}
                className={[onPick ? 'clickable' : '', pickedId === r.id ? 'picked' : ''].filter(Boolean).join(' ')}
                title={onPick ? '点击在右侧查看该节点' : undefined}
                onClick={() => onPick?.(r.id)}
              >
                <td>
                  <div className="rr-name">
                    <NodeIcon type={r.nodeType} className="rr-ico" /> {r.title}
                  </div>
                  <code className="rr-meta">
                    {r.id} · {r.nodeType}
                  </code>
                </td>
                <td>
                  <span className={`rr-status ${statusClass(r.status)}`}>
                    {statusLabel(r.status)}
                  </span>
                  {r.simulated && (
                    <span
                      className={`pill rr-sim ${r.simulated === 'fail' ? 'rr-sim-fail' : 'rr-sim-ok'}`}
                      title="干跑注入的模拟结果（不是真实执行）"
                    >
                      模拟{r.simulated === 'fail' ? '失败' : '成功'}
                    </span>
                  )}
                  {r.error && <div className="hint err">{r.error}</div>}
                </td>
                <td>{r.outputText ? <pre className="out rr-out">{r.outputText}</pre> : <span className="rr-none">—</span>}</td>
                <td>
                  {r.wouldSend && r.wouldSend.length > 0 ? (
                    <code className="rr-send">{r.wouldSend.join(', ')}</code>
                  ) : (
                    <span className="rr-none">—</span>
                  )}
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}
