// Markdown 渲染组件：插件 README 等第三方文档展示用。
// 安全策略：先把 HTML 尖括号转义再交给 marked —— 第三方文档里的
// <script>/onerror 等原始 HTML 一律以字面文本呈现，不进 DOM。
import { useMemo } from 'react';
import { marked } from 'marked';
import './markdown.css';

function escapeHtml(src: string): string {
  return src.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
}

export default function Markdown({ source }: { source: string }) {
  const html = useMemo(() => {
    try {
      return marked.parse(escapeHtml(source), { async: false, gfm: true, breaks: false }) as string;
    } catch {
      return '';
    }
  }, [source]);
  return <div className="md-doc" dangerouslySetInnerHTML={{ __html: html }} />;
}
