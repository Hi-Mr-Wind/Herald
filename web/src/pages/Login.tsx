// 登录页：登录（默认 admin/123456）→ 首次登录强制改密 → 进系统。
// must_change_password=true 时同一卡片切换到改密步骤（改密接口需要刚签发的会话 token）。
// 视觉：MinIO/Supabase 风格分栏——左栏 ~55% 写死的轮播宣传区（纯 CSS/内联 SVG，不引图片文件），
// 右栏 ~45% 登录卡片；窄屏（<900px）隐藏左栏折叠为单栏（auth.css 媒体查询）。
import { useEffect, useState } from 'react';
import type { FormEvent, ReactNode } from 'react';
import { ApiError, changePassword, login } from '../api/client';
import {
  clearSession,
  isLoggedIn,
  saveSession,
  validateNewPassword,
  validatePasswordConfirm,
} from '../lib/auth';
import { useTheme } from '../lib/theme';
import ThemeToggle from '../components/ThemeToggle';
import '../components/auth.css';

function errText(e: unknown, fallback: string): string {
  return e instanceof ApiError && e.message ? e.message : fallback;
}

/* ─────────────────────────────────────────────────────────────
 * 写死的轮播内容：大幅宣传语 + 副句 + 内联 SVG 抽象插画（每张不同配色，深蓝灰系）。
 * 插画纯装饰（aria-hidden），全部几何图形手绘，无外部图片资源。
 * ───────────────────────────────────────────────────────────── */
interface Slide {
  key: string;
  title: string;
  sub: string;
  tags: string[];
  art: ReactNode;
}

const SLIDES: Slide[] = [
  {
    key: 'deliver',
    title: '可靠投递',
    sub: '类消息队列语义：自动重试、死信兜底、幂等去重，一条消息都不能少。',
    tags: ['重试退避', '死信队列', '幂等去重'],
    art: (
      <svg viewBox="0 0 520 440" fill="none" aria-hidden="true">
        {/* 生产者卡片 */}
        <rect x="36" y="84" width="132" height="58" rx="13" stroke="currentColor" strokeWidth="2.5" />
        <path d="M60 106h72M60 122h44" stroke="currentColor" strokeWidth="4" strokeLinecap="round" opacity=".55" />
        <path d="M176 113h62" stroke="currentColor" strokeWidth="2.5" strokeDasharray="7 7" opacity=".75" />
        <path d="M238 113l-13-8v16z" fill="currentColor" opacity=".75" />
        {/* 队列堆叠 */}
        <rect x="252" y="52" width="152" height="44" rx="11" stroke="currentColor" strokeWidth="2.5" />
        <rect x="252" y="108" width="152" height="44" rx="11" stroke="currentColor" strokeWidth="2.5" opacity=".72" />
        <rect x="252" y="164" width="152" height="44" rx="11" stroke="currentColor" strokeWidth="2.5" opacity=".45" />
        <path d="M280 74h64M280 130h48M280 186h56" stroke="currentColor" strokeWidth="4" strokeLinecap="round" opacity=".4" />
        {/* 投递成功 */}
        <path d="M412 130h30" stroke="currentColor" strokeWidth="2.5" strokeDasharray="7 7" opacity=".75" />
        <path d="M442 130l-13-8v16z" fill="currentColor" opacity=".75" />
        <circle cx="472" cy="130" r="30" stroke="currentColor" strokeWidth="2.5" />
        <path d="M459 130l9 9 18-20" stroke="currentColor" strokeWidth="4.5" strokeLinecap="round" strokeLinejoin="round" />
        {/* 重试环 */}
        <circle cx="196" cy="302" r="30" stroke="currentColor" strokeWidth="2.5" opacity=".7" />
        <path d="M184 292a13 13 0 1 1-3 18" stroke="currentColor" strokeWidth="3.2" strokeLinecap="round" opacity=".7" />
        <path d="M180 316l2-12 10 7z" fill="currentColor" opacity=".7" />
        <path d="M226 300h28" stroke="currentColor" strokeWidth="2.5" strokeDasharray="7 7" opacity=".5" />
        {/* 死信兜底 */}
        <rect x="272" y="272" width="182" height="88" rx="16" stroke="currentColor" strokeWidth="2.5" strokeDasharray="11 9" opacity=".72" />
        <path d="M304 308h116M304 330h74" stroke="currentColor" strokeWidth="4" strokeLinecap="round" opacity=".38" />
      </svg>
    ),
  },
  {
    key: 'plugin',
    title: '插件生态',
    sub: '社区协议即插即用，官方渠道同样走插件包；自定义渠道十分钟上线。',
    tags: ['即插即用', '声明式配置', '脚本扩展'],
    art: (
      <svg viewBox="0 0 520 440" fill="none" aria-hidden="true">
        {/* 中心枢纽 */}
        <circle cx="252" cy="222" r="52" stroke="currentColor" strokeWidth="2.5" />
        <circle cx="252" cy="222" r="17" fill="currentColor" opacity=".85" />
        {/* 辐条 */}
        <path
          d="M252 170V102M252 274v68M200 222h-72M304 222h72M216 186l-50-44M288 258l50 44M216 258l-50 44M288 186l50-44"
          stroke="currentColor"
          strokeWidth="2.2"
          strokeDasharray="6 7"
          opacity=".5"
        />
        {/* 插件瓦片 */}
        <rect x="208" y="38" width="88" height="62" rx="13" stroke="currentColor" strokeWidth="2.5" />
        <rect x="208" y="342" width="88" height="62" rx="13" stroke="currentColor" strokeWidth="2.5" opacity=".8" />
        <rect x="46" y="191" width="88" height="62" rx="13" stroke="currentColor" strokeWidth="2.5" opacity=".8" />
        <rect x="370" y="191" width="88" height="62" rx="13" stroke="currentColor" strokeWidth="2.5" opacity=".9" />
        <rect x="100" y="86" width="88" height="62" rx="13" stroke="currentColor" strokeWidth="2.5" opacity=".55" />
        <rect x="318" y="268" width="88" height="62" rx="13" stroke="currentColor" strokeWidth="2.5" opacity=".55" />
        <rect x="100" y="298" width="88" height="62" rx="13" stroke="currentColor" strokeWidth="2.5" opacity=".4" />
        <rect x="318" y="88" width="88" height="62" rx="13" stroke="currentColor" strokeWidth="2.5" opacity=".4" />
        {/* 瓦片圆点 */}
        <circle cx="252" cy="69" r="6" fill="currentColor" opacity=".85" />
        <circle cx="252" cy="373" r="6" fill="currentColor" opacity=".7" />
        <circle cx="90" cy="222" r="6" fill="currentColor" opacity=".7" />
        <circle cx="414" cy="222" r="6" fill="currentColor" opacity=".75" />
        <circle cx="144" cy="117" r="5" fill="currentColor" opacity=".5" />
        <circle cx="362" cy="299" r="5" fill="currentColor" opacity=".5" />
        <circle cx="144" cy="329" r="5" fill="currentColor" opacity=".4" />
        <circle cx="362" cy="119" r="5" fill="currentColor" opacity=".4" />
      </svg>
    ),
  },
  {
    key: 'flow',
    title: '工作流编排',
    sub: '拖拽搭建升级链，if / loop / 条件路由全支持，自由搭配，强大稳定。',
    tags: ['拖拽编排', '条件路由', '升级链'],
    art: (
      <svg viewBox="0 0 520 440" fill="none" aria-hidden="true">
        {/* 起点 */}
        <rect x="36" y="188" width="104" height="60" rx="14" stroke="currentColor" strokeWidth="2.5" />
        <path d="M148 218h52" stroke="currentColor" strokeWidth="2.5" strokeDasharray="7 7" opacity=".7" />
        <path d="M200 218l-13-8v16z" fill="currentColor" opacity=".7" />
        {/* 条件菱形 */}
        <path d="M286 166l58 52-58 52-58-52z" stroke="currentColor" strokeWidth="2.5" />
        <path d="M270 202a12 12 0 1 1 14 12v8" stroke="currentColor" strokeWidth="3.4" strokeLinecap="round" opacity=".65" />
        <circle cx="284" cy="234" r="2.6" fill="currentColor" opacity=".65" />
        {/* 分支 */}
        <path d="M344 218h28V116h36" stroke="currentColor" strokeWidth="2.5" strokeDasharray="7 7" opacity=".75" />
        <path d="M408 116l-13-8v16z" fill="currentColor" opacity=".75" />
        <path d="M344 218h28v102h36" stroke="currentColor" strokeWidth="2.5" strokeDasharray="7 7" opacity=".55" />
        <path d="M408 320l-13-8v16z" fill="currentColor" opacity=".55" />
        <rect x="408" y="88" width="76" height="56" rx="13" stroke="currentColor" strokeWidth="2.5" />
        <rect x="408" y="292" width="76" height="56" rx="13" stroke="currentColor" strokeWidth="2.5" opacity=".7" />
        <path d="M430 112h32M430 316h32" stroke="currentColor" strokeWidth="4" strokeLinecap="round" opacity=".42" />
        {/* loop 回环 */}
        <path
          d="M446 348v34c0 22-16 34-42 34H190c-26 0-42-12-42-34v-30"
          stroke="currentColor"
          strokeWidth="2.5"
          strokeDasharray="8 8"
          opacity=".55"
        />
        <path d="M148 340l-8 14h16z" fill="currentColor" opacity=".55" />
        {/* 装饰节点 */}
        <circle cx="88" cy="218" r="5" fill="currentColor" opacity=".8" />
        <circle cx="286" cy="120" r="5" fill="currentColor" opacity=".4" />
      </svg>
    ),
  },
  {
    key: 'ai',
    title: 'AI 就绪',
    sub: 'MCP 即开即用：让 AI 助手帮你配置路由、排查投递、管理插件与工作流。',
    tags: ['MCP Server', '智能运维', 'dry-run 先行'],
    art: (
      <svg viewBox="0 0 520 440" fill="none" aria-hidden="true">
        {/* 神经网络 */}
        <circle cx="150" cy="118" r="12" stroke="currentColor" strokeWidth="2.5" />
        <circle cx="150" cy="222" r="12" stroke="currentColor" strokeWidth="2.5" />
        <circle cx="150" cy="326" r="12" stroke="currentColor" strokeWidth="2.5" />
        <rect x="244" y="158" width="112" height="112" rx="24" stroke="currentColor" strokeWidth="2.5" />
        <circle cx="300" cy="214" r="15" fill="currentColor" opacity=".85" />
        <circle cx="422" cy="148" r="12" stroke="currentColor" strokeWidth="2.5" opacity=".8" />
        <circle cx="442" cy="258" r="12" stroke="currentColor" strokeWidth="2.5" opacity=".8" />
        <circle cx="410" cy="352" r="12" stroke="currentColor" strokeWidth="2.5" opacity=".6" />
        <path
          d="M162 118l82 66M162 222h82M162 326l82-68M356 190l54-32M356 226l74 26M356 252l46 88"
          stroke="currentColor"
          strokeWidth="2.2"
          strokeDasharray="6 7"
          opacity=".45"
        />
        {/* 火花点缀 */}
        <path d="M212 74l6.5 17 17 6.5-17 6.5-6.5 17-6.5-17-17-6.5 17-6.5z" fill="currentColor" opacity=".9" />
        <path d="M398 80l5 13 13 5-13 5-5 13-5-13-13-5 13-5z" fill="currentColor" opacity=".65" />
        <path d="M330 384l4.5 12 12 4.5-12 4.5-4.5 12-4.5-12-12-4.5 12-4.5z" fill="currentColor" opacity=".5" />
        <path d="M96 388l3.5 9 9 3.5-9 3.5-3.5 9-3.5-9-9-3.5 9-3.5z" fill="currentColor" opacity=".38" />
      </svg>
    ),
  },
];

/** 自动轮播间隔（毫秒） */
const AUTOPLAY_MS = 5000;

export default function Login() {
  const theme = useTheme();
  const logoSrc = theme === 'dark' ? '/logo-dark.svg' : '/logo.svg';
  // 已登录访问 /login → 自动进系统
  useEffect(() => {
    if (isLoggedIn()) window.location.hash = '#/';
  }, []);

  // —— 轮播状态：悬停 / 键盘聚焦时暂停自动播放 ——
  const [slide, setSlide] = useState(0);
  const [hovering, setHovering] = useState(false);
  const [focusing, setFocusing] = useState(false);
  const paused = hovering || focusing;

  useEffect(() => {
    if (paused) return;
    const timer = window.setInterval(() => {
      setSlide((i) => (i + 1) % SLIDES.length);
    }, AUTOPLAY_MS);
    return () => window.clearInterval(timer);
  }, [paused, slide]); // slide 变化（含手动切换）后重新计时

  const goto = (i: number) => setSlide(((i % SLIDES.length) + SLIDES.length) % SLIDES.length);

  // —— 鉴权流程（保持原样：登录 → 强制改密 → 新口令自动重登） ——
  const [step, setStep] = useState<'login' | 'change'>('login');
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [oldPw, setOldPw] = useState('');
  const [newPw, setNewPw] = useState('');
  const [confirmPw, setConfirmPw] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);

  async function doLogin(e: FormEvent) {
    e.preventDefault();
    if (busy) return;
    setError('');
    setBusy(true);
    try {
      const res = await login(username.trim(), password);
      // 写入会话：token 是改密步骤的 Bearer，也是进系统后的鉴权凭据
      saveSession(res);
      if (res.must_change_password) {
        setPassword('');
        setStep('change');
      } else {
        window.location.hash = '#/';
      }
    } catch (err) {
      setError(errText(err, '登录失败，请稍后重试'));
    } finally {
      setBusy(false);
    }
  }

  async function doChange(e: FormEvent) {
    e.preventDefault();
    if (busy) return;
    const invalid = validateNewPassword(newPw) ?? validatePasswordConfirm(newPw, confirmPw);
    if (invalid) {
      setError(invalid);
      return;
    }
    setError('');
    setBusy(true);
    try {
      await changePassword(oldPw, newPw);
      // 后端改密会作废当前会话 token → 用新口令重新登录换取新会话后进系统。
      const fresh = await login(username.trim(), newPw);
      saveSession(fresh);
      window.location.hash = '#/';
    } catch (err) {
      setError(errText(err, '修改密码失败，请稍后重试'));
    } finally {
      setBusy(false);
    }
  }

  function backToLogin() {
    clearSession();
    setStep('login');
    setUsername('');
    setPassword('');
    setOldPw('');
    setNewPw('');
    setConfirmPw('');
    setError('');
  }

  return (
    <div className="login-split">
      <ThemeToggle className="login-theme-toggle" />
      {/* ── 左栏：写死的轮播宣传区 ── */}
      <aside
        className="login-hero"
        onMouseEnter={() => setHovering(true)}
        onMouseLeave={() => setHovering(false)}
        onFocus={() => setFocusing(true)}
        onBlur={() => setFocusing(false)}
        aria-roledescription="轮播"
        aria-label="产品宣传"
      >
        <div className="hero-brand">
          <img src={logoSrc} alt="Herald" className="hero-logo-img" />
        </div>

        <div className="hero-stage">
          {SLIDES.map((s, i) => (
            <div
              key={s.key}
              className={`hero-slide hs-${s.key}${i === slide ? ' is-active' : ''}`}
              aria-hidden={i !== slide}
            >
              <div className="hero-art">{s.art}</div>
              <div className="hero-copy">
                <h2 className="hero-title">{s.title}</h2>
                <p className="hero-sub">{s.sub}</p>
                <ul className="hero-tags">
                  {s.tags.map((t) => (
                    <li key={t}>{t}</li>
                  ))}
                </ul>
              </div>
            </div>
          ))}
        </div>

        <button
          type="button"
          className="hero-arrow hero-prev"
          onClick={() => goto(slide - 1)}
          aria-label="上一张"
        >
          <svg viewBox="0 0 24 24" fill="none" aria-hidden="true">
            <path d="M14.5 6l-6 6 6 6" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round" />
          </svg>
        </button>
        <button
          type="button"
          className="hero-arrow hero-next"
          onClick={() => goto(slide + 1)}
          aria-label="下一张"
        >
          <svg viewBox="0 0 24 24" fill="none" aria-hidden="true">
            <path d="M9.5 6l6 6-6 6" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round" />
          </svg>
        </button>

        <div className="hero-dots" role="tablist" aria-label="幻灯片切换">
          {SLIDES.map((s, i) => (
            <button
              key={s.key}
              type="button"
              role="tab"
              aria-selected={i === slide}
              aria-label={`切换到第 ${i + 1} 张：${s.title}`}
              className={`hero-dot${i === slide ? ' is-active' : ''}`}
              onClick={() => goto(i)}
            />
          ))}
        </div>
      </aside>

      {/* ── 右栏：登录 / 强制改密卡片 ── */}
      <main className="login-side">
        <div className="auth-card">
          <div className="auth-brand">
            <img src={logoSrc} alt="Herald" className="auth-logo-img" />
          </div>
          <p className="auth-tagline">可靠的通知聚合平台</p>

          {step === 'login' ? (
            <form onSubmit={doLogin}>
              <h2>登录</h2>
              <p className="auth-sub">登录管理控制台</p>
              <label htmlFor="login-username">用户名</label>
              <input
                id="login-username"
                value={username}
                onChange={(e) => setUsername(e.target.value)}
                autoComplete="username"
                autoFocus
                required
              />
              <label htmlFor="login-password">密码</label>
              <input
                id="login-password"
                type="password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                autoComplete="current-password"
                required
              />
              <button className="auth-btn" type="submit" disabled={busy || !username.trim() || !password}>
                {busy ? '登录中…' : '登录'}
              </button>
            </form>
          ) : (
            <form onSubmit={doChange}>
              <h2>修改密码</h2>
              <p className="auth-sub">首次登录需要设置新密码</p>
              <label htmlFor="pw-old">旧密码</label>
              <input
                id="pw-old"
                type="password"
                value={oldPw}
                onChange={(e) => setOldPw(e.target.value)}
                autoComplete="current-password"
                autoFocus
                required
              />
              <label htmlFor="pw-new">新密码（至少 6 位）</label>
              <input
                id="pw-new"
                type="password"
                value={newPw}
                onChange={(e) => setNewPw(e.target.value)}
                autoComplete="new-password"
                required
              />
              <label htmlFor="pw-confirm">确认新密码</label>
              <input
                id="pw-confirm"
                type="password"
                value={confirmPw}
                onChange={(e) => setConfirmPw(e.target.value)}
                autoComplete="new-password"
                required
              />
              <button className="auth-btn" type="submit" disabled={busy || !oldPw || !newPw || !confirmPw}>
                {busy ? '保存中…' : '保存新密码并进入系统'}
              </button>
              <p className="auth-hint">
                新密码需两次一致且不少于 6 位。&nbsp;
                <a href="#" onClick={(e) => { e.preventDefault(); backToLogin(); }}>返回登录</a>
              </p>
            </form>
          )}

          {error ? <div className="auth-err" role="alert">{error}</div> : null}
        </div>

        <p className="login-side-note">初始账号 admin / 123456，首次登录后请立即修改密码。</p>
      </main>

      {/* 右下角版权 / 版本 / 官网小字 */}
      <div className="login-foot">
        © {new Date().getFullYear()} Herald · Apache-2.0 · v0.1.0 ·{' '}
        <a href="https://herald.sms4j.com/" target="_blank" rel="noreferrer" title="打开 Herald 官网">
          herald.sms4j.com ↗
        </a>
      </div>
    </div>
  );
}
