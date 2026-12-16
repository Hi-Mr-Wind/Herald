import { NavLink, Route, Routes, useLocation } from 'react-router-dom';
import Dashboard from './pages/Dashboard';
import Channels from './pages/Channels';
import RoutesPage from './pages/Routes';
import WorkflowEditor from './pages/WorkflowEditor';
import Notify from './pages/Notify';
import MessagesRuns from './pages/MessagesRuns';
import History from './pages/History';
import Audit from './pages/Audit';
import Logs from './pages/Logs';
import Login from './pages/Login';
import Settings from './pages/Settings';
import Account from './pages/Account';
import Plugins from './pages/Plugins';
import { getToken, logout, onUnauthorized } from './api/client';
import { clearSession } from './lib/auth';
import ThemeToggle from './components/ThemeToggle';
import { useEffect } from 'react';

const nav = [
  { to: '/', label: '概览', end: true },
  { to: '/channels', label: '渠道' },
  { to: '/routes', label: '路由' },
  { to: '/workflow', label: '工作流编排' },
  { to: '/notify', label: '发通知' },
  { to: '/runs', label: '工作流运行' },
  { to: '/history', label: '消息历史' },
  { to: '/audit', label: '审计日志' },
  { to: '/logs', label: '系统日志' },
  { to: '/plugins', label: '插件' },
  { to: '/settings', label: '设置' },
  { to: '/account', label: '账号与密钥' },
];

export default function App() {
  const location = useLocation();
  // 登录页整屏独立渲染（无侧栏/导航）：HashRouter 下登录路由为 /login（地址栏 #/login）。
  const isLogin =
    location.hash === '#/login' ||
    window.location.hash === '#/login' ||
    location.pathname.replace(/\/+$/, '') === '/login';

  // 登录守卫：无 token 时任何 401 → 跳登录页（onUnauthorized 由 client.ts 触发）。
  useEffect(() => {
    if (!getToken()) {
      window.location.hash = '#/login';
    }
  }, []);
  useEffect(() => onUnauthorized(() => {
    window.location.hash = '#/login';
  }), []);

  if (isLogin) {
    return <Login />;
  }

  return (
    <div className="layout">
      <aside className="sidebar">
        <div className="brand"><img src="/icon.svg" alt="" className="brand-icon" />Herald</div>
        <nav>
          {nav.map((n) => (
            <NavLink key={n.to} to={n.to} end={n.end} className={({ isActive }) => (isActive ? 'active' : '')}>
              {n.label}
            </NavLink>
          ))}
        </nav>
        <div className="foot">
          <a
            className="foot-site"
            href="https://herald.sms4j.com/"
            target="_blank"
            rel="noreferrer"
            title="打开 Herald 官网"
          >
            官网 herald.sms4j.com ↗
          </a>
          <a
            href="#"
            onClick={(e) => {
              e.preventDefault();
              // 退出：通知服务端注销并清本地会话，否则 Login 的已登录跳转会弹回系统。
              void logout();
              clearSession();
              window.location.hash = '#/login';
            }}
          >
            退出登录
          </a>
        </div>
      </aside>
      <main className="content">
        <div className="content-bar">
          <ThemeToggle />
        </div>
        <Routes>
          <Route path="/" element={<Dashboard />} />
          <Route path="/channels" element={<Channels />} />
          <Route path="/routes" element={<RoutesPage />} />
          <Route path="/workflow" element={<WorkflowEditor />} />
          <Route path="/workflow/:routeId" element={<WorkflowEditor />} />
          <Route path="/notify" element={<Notify />} />
          <Route path="/runs" element={<MessagesRuns />} />
          <Route path="/history" element={<History />} />
          <Route path="/audit" element={<Audit />} />
          <Route path="/logs" element={<Logs />} />
          <Route path="/plugins" element={<Plugins />} />
          <Route path="/settings" element={<Settings />} />
          <Route path="/account" element={<Account />} />
        </Routes>
      </main>
    </div>
  );
}
