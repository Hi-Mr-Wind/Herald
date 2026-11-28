// 账号与密钥页：修改密码卡（改密后自动重登录换新 token）+ API Key 管理。
// AccountPanel 可独立嵌入（如 /settings），默认导出为整页（修改密码 + API Key 两栏）。
import { useCallback, useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { api, changePassword, login } from '../api/client';
import type { ApiKeyInfo } from '../api/types';
import {
  getUsername,
  saveSession,
  validateNewPassword,
  validatePasswordConfirm,
} from '../lib/auth';
import { errOf, fmtTime } from '../lib/util';
import '../components/auth.css';

/** 创建接口返回完整信息 + 仅此一次的明文 key。 */
type ApiKeyCreated = ApiKeyInfo & { key: string };

const CURL_EXAMPLE =
  'curl -X POST http://localhost:8080/v1/notify -H "Authorization: Bearer <key>" ' +
  '-H "Content-Type: application/json" -d \'{"route_id":"default","payload":{"title":"hello"}}\'';

/** 修改密码卡：旧/新/确认口令 + 前端校验；成功后以新口令重登录（后端改密会作废旧会话）。 */
function PasswordCard() {
  const username = getUsername();
  const [oldPw, setOldPw] = useState('');
  const [newPw, setNewPw] = useState('');
  const [confirmPw, setConfirmPw] = useState('');
  const [busy, setBusy] = useState(false);
  const [msg, setMsg] = useState<{ kind: 'ok' | 'bad'; text: string } | null>(null);

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (busy) return;
    const invalid = validateNewPassword(newPw) ?? validatePasswordConfirm(newPw, confirmPw);
    if (invalid) {
      setMsg({ kind: 'bad', text: invalid });
      return;
    }
    setBusy(true);
    setMsg(null);
    try {
      await changePassword(oldPw, newPw);
      // 后端改密会作废旧会话 token → 用新口令重新登录拿新 token（同 Login 的改密闭环）。
      const fresh = await login(username, newPw);
      saveSession(fresh);
      setOldPw('');
      setNewPw('');
      setConfirmPw('');
      setMsg({ kind: 'ok', text: '密码已修改' });
    } catch (err) {
      setMsg({ kind: 'bad', text: '修改失败：' + errOf(err) });
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className="akey-panel">
      <h3>修改密码</h3>
      <p className="akey-desc">
        当前登录用户：<code>{username || '—'}</code>。修改成功后会自动以新密码重新登录（旧会话随之作废）。
      </p>
      <form className="pw-form" onSubmit={submit}>
        <label htmlFor="acc-pw-old">旧密码</label>
        <input
          id="acc-pw-old"
          type="password"
          value={oldPw}
          onChange={(e) => setOldPw(e.target.value)}
          autoComplete="current-password"
          required
        />
        <label htmlFor="acc-pw-new">新密码（至少 6 位）</label>
        <input
          id="acc-pw-new"
          type="password"
          value={newPw}
          onChange={(e) => setNewPw(e.target.value)}
          autoComplete="new-password"
          required
        />
        <label htmlFor="acc-pw-confirm">确认新密码</label>
        <input
          id="acc-pw-confirm"
          type="password"
          value={confirmPw}
          onChange={(e) => setConfirmPw(e.target.value)}
          autoComplete="new-password"
          required
        />
        <button className="auth-btn" type="submit" disabled={busy || !oldPw || !newPw || !confirmPw}>
          {busy ? '提交中…' : '修改密码'}
        </button>
      </form>
      {msg ? <div className={'akey-msg ' + msg.kind}>{msg.text}</div> : null}
    </section>
  );
}

export function AccountPanel() {
  const [keys, setKeys] = useState<ApiKeyInfo[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [name, setName] = useState('');
  const [busy, setBusy] = useState(false);
  const [created, setCreated] = useState<ApiKeyCreated | null>(null);
  const [copied, setCopied] = useState(false);
  const [revokingId, setRevokingId] = useState<string | null>(null);
  const [msg, setMsg] = useState<{ kind: 'ok' | 'bad'; text: string } | null>(null);

  const load = useCallback(async () => {
    setLoading(true);
    setError('');
    try {
      setKeys(await api.get<ApiKeyInfo[]>('/v1/admin/api-keys'));
    } catch (e) {
      setError(errOf(e));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    load();
  }, [load]);

  async function createKey(e: FormEvent) {
    e.preventDefault();
    const n = name.trim();
    if (!n || busy) return;
    setBusy(true);
    setMsg(null);
    setCreated(null);
    setCopied(false);
    try {
      const k = await api.post<ApiKeyCreated>('/v1/admin/api-keys', { name: n });
      setCreated(k); // 明文 key 仅此一次展示
      setName('');
      await load();
    } catch (err) {
      setMsg({ kind: 'bad', text: '创建失败：' + errOf(err) });
    } finally {
      setBusy(false);
    }
  }

  function copyKey() {
    if (!created) return;
    navigator.clipboard
      .writeText(created.key)
      .then(() => {
        setCopied(true);
        window.setTimeout(() => setCopied(false), 2000);
      })
      .catch(() => {
        setMsg({ kind: 'bad', text: '复制失败，请手动选中上方 Key 复制。' });
      });
  }

  async function revokeKey(k: ApiKeyInfo) {
    if (k.revoked || revokingId) return;
    const ok = window.confirm(
      `确定吊销 API Key「${k.name}」（前缀 ${k.key_prefix}）？\n吊销后使用该 Key 的调用将立即失败。`,
    );
    if (!ok) return;
    setRevokingId(k.id);
    setMsg(null);
    try {
      await api.del('/v1/admin/api-keys/' + encodeURIComponent(k.id));
      setMsg({ kind: 'ok', text: `已吊销「${k.name}」` });
      await load();
    } catch (err) {
      setMsg({ kind: 'bad', text: '吊销失败：' + errOf(err) });
    } finally {
      setRevokingId(null);
    }
  }

  return (
    <section className="akey-panel">
      <h3>API Key 管理</h3>
      <p className="akey-desc">
        程序化接入请在请求头带 <code>Authorization: Bearer &lt;key&gt;</code>；示例：
      </p>
      <pre className="akey-curl">{CURL_EXAMPLE}</pre>

      <form className="akey-create" onSubmit={createKey}>
        <div className="akey-name-field">
          <label htmlFor="akey-name">Key 名称</label>
          <input
            id="akey-name"
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder="例如：ci-pipeline"
            maxLength={64}
          />
        </div>
        <button type="submit" disabled={busy || !name.trim()}>
          {busy ? '创建中…' : '创建 Key'}
        </button>
      </form>

      {created ? (
        <div className="akey-once" role="alert">
          <div className="akey-once-title">
            <b>仅此一次显示，请妥善保存。</b> 关闭后将无法再次查看完整 Key，只能吊销后重新创建。
          </div>
          <div className="akey-once-row">
            <code>{created.key}</code>
            <button type="button" className={copied ? 'copied' : ''} onClick={copyKey}>
              {copied ? '已复制' : '复制'}
            </button>
            <button type="button" onClick={() => setCreated(null)}>
              我已保存
            </button>
          </div>
        </div>
      ) : null}

      {msg ? <div className={'akey-msg ' + msg.kind}>{msg.text}</div> : null}
      {error ? <div className="akey-msg bad">{error}</div> : null}

      {loading ? (
        <div className="akey-loading">加载中…</div>
      ) : keys.length === 0 ? (
        <div className="akey-empty">暂无 API Key。创建后可用于程序化接入（Bearer 鉴权）。</div>
      ) : (
        <table className="akey-table">
          <thead>
            <tr>
              <th>名称</th>
              <th>前缀</th>
              <th>创建时间</th>
              <th>最近使用</th>
              <th>状态</th>
              <th className="akey-actions">操作</th>
            </tr>
          </thead>
          <tbody>
            {keys.map((k) => (
              <tr key={k.id}>
                <td>{k.name}</td>
                <td className="akey-prefix">{k.key_prefix}</td>
                <td className="akey-time">{fmtTime(k.created_at)}</td>
                <td className="akey-time">{fmtTime(k.last_used_at)}</td>
                <td>
                  {k.revoked ? (
                    <span className="akey-pill bad">已吊销</span>
                  ) : (
                    <span className="akey-pill ok">有效</span>
                  )}
                </td>
                <td className="akey-actions">
                  {k.revoked ? (
                    <span className="akey-time">—</span>
                  ) : (
                    <button
                      type="button"
                      className="akey-revoke"
                      onClick={() => revokeKey(k)}
                      disabled={revokingId === k.id}
                    >
                      {revokingId === k.id ? '吊销中…' : '吊销'}
                    </button>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  );
}

export default function Account() {
  return (
    <div>
      <div className="akey-page-head">
        <h1>账号与 API Key</h1>
        <small>登录安全、修改密码与程序化接入凭据</small>
      </div>
      <div className="akey-cols">
        <PasswordCard />
        <AccountPanel />
      </div>
    </div>
  );
}
