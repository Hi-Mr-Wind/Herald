// 数据探针：可编辑的运行输入样例（payload/variables/targets/priority）+
// 「从最近消息取样」（GET /v1/admin/messages?limit=1 → GET /v1/messages/{id}）+
// 等价 curl 示例（动态生成 route_id）。干跑对话框默认携带这份样例。
import { useMemo, useState } from 'react';
import './flow.css';
import { api } from '../../api/client';
import type { MessageDetail, MessageSummary } from '../../api/types';
import {
  DRY_SAMPLE_HINT,
  RUN_INPUT_HINT,
  SAMPLE_BUTTON_LABEL,
  SAMPLE_SECTION_TITLE,
} from './content';

/** 运行输入样例（文本态，便于编辑与校验；干跑前 parseRunSample）。 */
export type RunSample = {
  payloadText: string;
  variablesText: string;
  targetsText: string;
  priority: string;
};

export const DEFAULT_SAMPLE: RunSample = {
  payloadText: '{\n  "title": "示例告警",\n  "severity": "P1"\n}',
  variablesText: '{}',
  targetsText: '[]',
  priority: 'normal',
};

export type ParsedSample = {
  payload: Record<string, unknown>;
  variables: Record<string, string>;
  targets: { kind: string; id: string }[];
  priority: string;
};

function parseObj(text: string, label: string): Record<string, unknown> {
  const t = text.trim();
  if (!t) return {};
  let v: unknown;
  try {
    v = JSON.parse(t);
  } catch (e) {
    throw new Error(`${label} JSON 无效: ${e instanceof Error ? e.message : String(e)}`);
  }
  if (typeof v !== 'object' || v === null || Array.isArray(v)) throw new Error(`${label} 必须是 JSON 对象`);
  return v as Record<string, unknown>;
}

/** 样例文本 → 干跑请求体（payload/variables/targets/priority），JSON 无效时抛错。 */
export function parseRunSample(s: RunSample): ParsedSample {
  const payload = parseObj(s.payloadText, 'payload');
  const varsRaw = parseObj(s.variablesText, 'variables');
  const variables: Record<string, string> = {};
  for (const [k, v] of Object.entries(varsRaw)) variables[k] = typeof v === 'string' ? v : JSON.stringify(v);
  const t = s.targetsText.trim();
  let targets: { kind: string; id: string }[] = [];
  if (t) {
    let v: unknown;
    try {
      v = JSON.parse(t);
    } catch (e) {
      throw new Error(`targets JSON 无效: ${e instanceof Error ? e.message : String(e)}`);
    }
    if (!Array.isArray(v)) throw new Error('targets 必须是 JSON 数组（[{kind,id}]）');
    targets = v.map((x) => {
      const o = (x ?? {}) as Record<string, unknown>;
      return { kind: String(o.kind ?? ''), id: String(o.id ?? '') };
    });
  }
  return { payload, variables, targets, priority: s.priority || '' };
}

/** 等价 curl 示例（route_id 动态；样例 JSON 无效时降级为占位体）。 */
export function buildCurl(routeId: string, s: RunSample): string {
  const rid = routeId || '<route_id>';
  let body: string;
  try {
    const p = parseRunSample(s);
    body = JSON.stringify({
      route_id: rid,
      payload: p.payload,
      variables: p.variables,
      targets: p.targets,
      ...(p.priority ? { priority: p.priority } : {}),
    });
  } catch {
    body = JSON.stringify({ route_id: rid, payload: { title: '示例告警' } });
  }
  return `curl -X POST http://localhost:8080/v1/notify \\\n  -H 'Content-Type: application/json' \\\n  -d '${body}'`;
}

export type DataProbeProps = {
  sample: RunSample;
  onChange: (patch: Partial<RunSample>) => void;
  /** 当前工作流路由 id（curl 示例用）。 */
  routeId?: string;
};

export default function DataProbe({ sample, onChange, routeId }: DataProbeProps) {
  const [busy, setBusy] = useState(false);
  const [note, setNote] = useState<{ kind: 'ok' | 'bad'; text: string } | null>(null);
  const [copied, setCopied] = useState(false);

  const curl = useMemo(() => buildCurl(routeId ?? '', sample), [routeId, sample]);
  const parseErr = useMemo(() => {
    try {
      parseRunSample(sample);
      return '';
    } catch (e) {
      return e instanceof Error ? e.message : String(e);
    }
  }, [sample]);

  async function sampleFromMessage() {
    setBusy(true);
    setNote(null);
    try {
      const list = await api.get<MessageSummary[]>('/v1/admin/messages?limit=1');
      const first = Array.isArray(list) ? list[0] : undefined;
      if (!first || !first.id) {
        setNote({ kind: 'bad', text: '暂无历史消息：先通过 POST /v1/notify 发送一条，再取样' });
        return;
      }
      const m = await api.get<MessageDetail>('/v1/messages/' + encodeURIComponent(first.id));
      onChange({
        payloadText: JSON.stringify(m.payload ?? {}, null, 2),
        variablesText: JSON.stringify(m.variables ?? {}, null, 2),
        targetsText: JSON.stringify(m.targets ?? [], null, 2),
        priority: m.priority || 'normal',
      });
      setNote({ kind: 'ok', text: `已取样消息 ${m.id}（route ${m.route_id}）` });
    } catch (e) {
      setNote({ kind: 'bad', text: '取样失败: ' + (e instanceof Error ? e.message : String(e)) });
    } finally {
      setBusy(false);
    }
  }

  async function copyCurl() {
    try {
      await navigator.clipboard.writeText(curl);
      setCopied(true);
      setTimeout(() => setCopied(false), 1500);
    } catch {
      setNote({ kind: 'bad', text: '复制失败，请手动选择文本复制' });
    }
  }

  return (
    <div className="card data-probe">
      <h2>{SAMPLE_SECTION_TITLE}</h2>
      <div className="flow-form">
        <div className="hint">{RUN_INPUT_HINT}</div>
        <pre className="curl-pre">{curl}</pre>
        <div className="dp-actions">
          <button type="button" onClick={copyCurl}>
            {copied ? '已复制' : '复制 curl'}
          </button>
          <button type="button" disabled={busy} onClick={() => void sampleFromMessage()}>
            {busy ? '取样中…' : SAMPLE_BUTTON_LABEL}
          </button>
        </div>
        {note && <div className={`hint ${note.kind === 'bad' ? 'err' : ''}`}>{note.text}</div>}

        <label>payload JSON（消息内容）</label>
        <textarea
          rows={5}
          spellCheck={false}
          value={sample.payloadText}
          onChange={(e) => onChange({ payloadText: e.target.value })}
        />
        <label>variables JSON（消息变量，字符串键值）</label>
        <textarea
          rows={2}
          spellCheck={false}
          value={sample.variablesText}
          onChange={(e) => onChange({ variablesText: e.target.value })}
        />
        <label>targets JSON（消息目标数组，每项 {'{kind,id}'})</label>
        <textarea
          rows={2}
          spellCheck={false}
          value={sample.targetsText}
          onChange={(e) => onChange({ targetsText: e.target.value })}
        />
        <label>priority</label>
        <select value={sample.priority} onChange={(e) => onChange({ priority: e.target.value })}>
          <option value="">（缺省）</option>
          <option value="low">low</option>
          <option value="normal">normal</option>
          <option value="high">high</option>
          <option value="urgent">urgent</option>
        </select>
        {parseErr && <div className="hint err">{parseErr}</div>}
        <div className="hint">{DRY_SAMPLE_HINT}</div>
      </div>
    </div>
  );
}
