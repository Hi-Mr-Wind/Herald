// AI 生成工作流弹层：描述输入（3 个示例点选）/ 填充方式（替换或追加）/
// 是否用 LLM 开关（未配置时禁用并提示）/ 生成按钮（loading、失败内联报错）/
// 生成过程时间线（SSE 实时展示：命中意图、模型轮次、思考、工具、校验）。
// 顶部模式徽标诚实显示当前生成模式：规则模板生成（灰）/ AI 模型 · <model>（亮）——
// 配置判定取 GET /v1/admin/settings 的 llm_base_url + llm_model（均非空才算已配置）。
// 风格沿用现有对话框（dialog-backdrop/dialog/flow-form/actions/hint）。
import { useEffect, useRef, useState } from 'react';
import { Link } from 'react-router-dom';
import { ApiError } from '../../api/client';
import type { FillMode, GenerateProgressEvent, GenerateResult, LLMStatus } from '../../lib/gen';
import { generateWorkflow, generateWorkflowStream, getLLMStatus } from '../../lib/gen';
import '../../components/settings.css';

/** 描述示例（点选填入输入框）。 */
export const AI_EXAMPLES = [
  '钉钉发送失败就重发邮件并告警',
  '按优先级分级：紧急走钉钉+飞书，普通走邮件',
  '每天早上 9 点定时发送日报，夜间免打扰',
];

export default function AIGenerateDialog({
  routeId,
  hasContent,
  onApply,
  onClose,
}: {
  /** 当前路由 id（生成时绑定渠道槽位）。 */
  routeId?: string;
  /** 画布是否已有内容（决定填充方式默认值）。 */
  hasContent: boolean;
  /** 生成成功：把结果交给编辑器填充画布并展示 notes。 */
  onApply: (res: GenerateResult, mode: FillMode) => void;
  onClose: () => void;
}) {
  const [desc, setDesc] = useState('');
  const [mode, setMode] = useState<FillMode>(hasContent ? 'append' : 'replace');
  const [useLLM, setUseLLM] = useState(false);
  const [llm, setLlm] = useState<LLMStatus | null>(null); // null=加载中
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  // 生成过程时间线：规则引擎的步骤 / LLM 的轮次、思考、工具与校验结果。
  const [events, setEvents] = useState<GenerateProgressEvent[]>([]);
  const listRef = useRef<HTMLDivElement | null>(null);
  // 生成中的请求控制器：取消/关闭弹层时中断等待（长预算下不必干等 5 分钟）。
  const abortRef = useRef<AbortController | null>(null);

  // 关闭弹层（同时中断进行中的生成请求）。
  function close() {
    abortRef.current?.abort();
    onClose();
  }

  // 组件卸载时兜底中断，避免关闭后仍在后台生成并回填画布。
  useEffect(() => () => abortRef.current?.abort(), []);

  // 打开弹层即查 LLM 配置状态（未配置 → 开关禁用并提示；已配置 → 默认启用模型生成）。
  useEffect(() => {
    let alive = true;
    getLLMStatus().then((s) => {
      if (!alive) return;
      setLlm(s);
      if (s.configured) setUseLLM(true);
    });
    return () => {
      alive = false;
    };
  }, []);

  // 新事件到达时把过程面板滚到底部（用户能看到"正在生成到哪一步"）。
  useEffect(() => {
    const el = listRef.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [events]);

  async function generate() {
    if (!desc.trim() || busy) return;
    setBusy(true);
    setErr('');
    setEvents([]);
    const req = {
      description: desc.trim(),
      route_id: routeId,
      use_llm: useLLM && (llm?.configured ?? false),
    };
    const ac = new AbortController();
    abortRef.current = ac;
    try {
      let res: GenerateResult;
      try {
        res = await generateWorkflowStream(req, (ev) => setEvents((xs) => [...xs, ev]), ac.signal);
      } catch (e) {
        // 用户取消/关闭弹层：静默结束，不当成生成失败。
        if (e instanceof DOMException && e.name === 'AbortError') return;
        // 旧服务端没有流式端点（404/405）→ 静默回退同步生成，功能不丢。
        if (e instanceof ApiError && (e.status === 404 || e.status === 405)) {
          setEvents([
            {
              type: 'step',
              message: '服务端不支持流式过程，回退为同步生成…',
            },
          ]);
          res = await generateWorkflow(req);
        } else {
          throw e;
        }
      }
      onApply(res, mode);
    } catch (e) {
      if (!(e instanceof DOMException && e.name === 'AbortError')) {
        setErr('生成失败: ' + (e instanceof Error ? e.message : String(e)));
      }
    } finally {
      if (abortRef.current === ac) abortRef.current = null;
      if (!ac.signal.aborted) setBusy(false);
    }
  }

  const llmReady = llm?.configured ?? false;

  return (
    <div className="dialog-backdrop" onClick={close}>
      <div className="dialog ai-dialog" onClick={(e) => e.stopPropagation()}>
        <h2>AI 生成工作流</h2>
        {/* 顶部模式徽标：真实反映本次生成走哪条通路（配置 + 开关共同决定）。 */}
        <div className="ai-mode-row">
          {llm === null ? (
            <span className="pill ai-badge-rules">检查配置中…</span>
          ) : llmReady && useLLM ? (
            <span className="pill ai-badge-llm">AI 模型 · {llm.model}</span>
          ) : (
            <span className="pill ai-badge-rules">规则模板生成</span>
          )}
          <span className="muted">当前生成模式</span>
        </div>
        <div className="flow-form">
          <label>描述你要的工作流</label>
          <textarea
            value={desc}
            rows={4}
            spellCheck={false}
            placeholder="例如：钉钉发送失败就重发邮件并告警"
            onChange={(e) => setDesc(e.target.value)}
          />
          <div className="hint">示例（点选填入）：</div>
          <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap', marginBottom: 8 }}>
            {AI_EXAMPLES.map((ex) => (
              <button type="button" key={ex} title="填入描述框" onClick={() => setDesc(ex)}>
                {ex}
              </button>
            ))}
          </div>

          <label>填充方式</label>
          <div className="check" style={{ display: 'flex', gap: 16 }}>
            <label>
              <input
                type="radio"
                name="ai-fill-mode"
                checked={mode === 'replace'}
                onChange={() => setMode('replace')}
              />
              替换当前画布
            </label>
            <label>
              <input
                type="radio"
                name="ai-fill-mode"
                checked={mode === 'append'}
                onChange={() => setMode('append')}
              />
              追加到当前画布（id 冲突自动改名）
            </label>
          </div>

          <label>
            <input
              type="checkbox"
              checked={useLLM && llmReady}
              disabled={!llmReady || busy}
              onChange={(e) => setUseLLM(e.target.checked)}
            />
            {' 使用 LLM 生成（可选）'}
          </label>
          {llm === null ? (
            <div className="hint">正在检查 LLM 配置…</div>
          ) : llmReady ? (
            <div className="hint">
              AI 模型 · {llm.model}；生成结果必过 DSL 校验（flow.Validate + 干跑语义检查），失败自动重试一次。
            </div>
          ) : (
            <div className="hint">
              未配置大模型——在 <Link to="/settings" onClick={close}>设置 → AI 模型</Link>{' '}
              接入后可用；当前由 12 条意图规则生成。
            </div>
          )}

          {(busy || events.length > 0) && (
            <div className="ai-progress">
              <div className="ai-progress-head">
                <span className="ai-progress-title">
                  {busy ? <span className="ai-spinner" aria-hidden /> : null}
                  生成过程
                </span>
                <span className="muted">{events.length} 条</span>
              </div>
              <div className="ai-progress-list" ref={listRef}>
                {events.length === 0 && <div className="hint">正在提交生成请求…</div>}
                {events.map((ev, i) => (
                  <div key={i} className={`ai-progress-item ai-progress-${ev.type}`}>
                    <span className="ai-progress-dot" aria-hidden />
                    <div className="ai-progress-body">
                      <div className="ai-progress-msg">
                        {ev.message}
                        {ev.stage ? <code className="ai-progress-stage">{ev.stage}</code> : null}
                      </div>
                      {ev.detail ? <pre className="ai-progress-detail">{ev.detail}</pre> : null}
                    </div>
                  </div>
                ))}
              </div>
            </div>
          )}

          {err && <div className="hint err">{err}</div>}
          <div className="hint">
            生成只是起点：返回的 DSL 会填充进画布（必过后端 flow.Validate + dry_run 语义检查），可自由修改，保存即落地。
          </div>
        </div>
        <div className="actions">
          <button type="button" onClick={close}>
            取消
          </button>
          <button
            type="button"
            className="primary"
            disabled={busy || !desc.trim()}
            onClick={() => generate()}
          >
            {busy ? '生成中…' : '生成'}
          </button>
        </div>
      </div>
    </div>
  );
}
