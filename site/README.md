# Herald 官方文档站

基于 [VitePress](https://vitepress.dev/) 的静态文档站。内容在 `site/` 下，构建产物在 `.vitepress/dist`。

```bash
cd site
npm install
npm run dev      # 本地预览（热更新）
npm run build    # 产物：.vitepress/dist
npm run preview  # 预览构建结果
```

## 目录约定

```
site/
├── index.md              # 首页（layout: home）
├── guide/                # 定位、快速开始、概念、安装、配置、FAQ
├── tutorials/            # 可照着跑完的动手教程
├── workflow/             # 工作流模型 + 节点手册 + 模式库 + 调试
├── architecture/         # 架构与设计取舍
├── plugins/              # 插件体系、官方渠道、插件开发
├── ai/                   # MCP、自然语言生成
├── api/                  # 接入概览、完整 API 参考、错误与重试
├── reference/            # 消息格式、投递策略、路线图、开发指南
├── .vitepress/           # 配置、主题、Mermaid 组件
├── public/               # 静态资源（logo、favicon）
└── AUTHORING.md          # 写作规范（事实基线 + 页面模板，改文档前必读）
```

新增页面要同时在 `.vitepress/config.mts` 的 `sidebar` 登记，并从至少一个已有页面链过来。

## 实现要点

- **Mermaid**：`.vitepress/mermaid.ts` 把 ` ```mermaid ` 代码块改写成 `<Mermaid>` 组件；组件在客户端动态 `import('mermaid')`，避免 SSR 期访问 `window`，并跟随深浅色主题重绘。
- **行内代码里的 `{{ }}`**：Vue 会把 `{{ … }}` 当插值编译。`mermaid.ts` 给所有行内 `<code>` 加了 `v-pre`；**围栏代码块** 由 VitePress 自己处理。正文里若出现裸 `{{`，请写进反引号或 `::: v-pre` 容器。
- **frontmatter**：`description` 含冒号、花括号时**整条加引号**（YAML 解析会失败，构建直接报错）。
- **标题里带 `{id}`**：`#### GET /v1/messages/{id}` 末尾的 `{id}` 会被当成属性列表，必须转义成 `\{id\}`。
- **死链**：构建期检查，写错路径会失败——这是刻意的。

## 部署

产物是纯静态文件，任意静态托管都可以（GitHub Pages / Cloudflare Pages / Nginx / OSS + CDN）。

- 托管在**域名根**：默认 `base: '/'`，直接构建；
- 托管在**子路径**（如 GitHub Pages 项目页 `/herald/`）：`DOCS_BASE=/herald/ npm run build`；
- 上线前记得把 `config.mts` 里的 `sitemap.hostname` 换成真实域名；
- 站内搜索是纯前端的，不需要服务端。

## CI

`.github/workflows/ci.yml` 的 `docs` job 会 `npm ci && npm run build`，构建失败（死链、坏 frontmatter、坏组件）会阻塞合并。
