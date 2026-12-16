import { defineConfig } from 'vitepress'
import { mermaidPlugin } from './mermaid'

// 站点部署路径：默认挂在域名根；GitHub Pages 项目页可设 DOCS_BASE=/repo/ 后构建。
const base = process.env.DOCS_BASE || '/'

const repo = 'https://github.com/Hi-Mr-Wind/Herald'

export default defineConfig({
  lang: 'zh-CN',
  title: 'Herald',
  description: 'Herald —— 一呼百应的聚合通知平台。类 MQ 的可靠投递、可热插拔的渠道插件、配置驱动的工作流，以及对 AI 友好的 MCP 接口。',
  base,
  cleanUrls: true,
  srcExclude: ['AUTHORING.md', '**/README.md'],
  head: [
    ['link', { rel: 'icon', type: 'image/svg+xml', href: `${base}icon.svg` }],
    ['link', { rel: 'icon', href: `${base}favicon.ico`, sizes: 'any' }],
    ['meta', { name: 'theme-color', content: '#4F46E5' }],
    ['meta', { property: 'og:type', content: 'website' }],
    ['meta', { property: 'og:title', content: 'Herald —— 一呼百应的聚合通知平台' }],
    ['meta', { property: 'og:description', content: '一次调用，全渠道可靠送达。PostgreSQL/MySQL + 插件化渠道 + 工作流 DSL + MCP。' }]
  ],

  markdown: {
    lineNumbers: true,
    image: { lazyLoading: true },
    config: (md) => mermaidPlugin(md),
    theme: {
      light: 'github-light',
      dark: 'github-dark'
    }
  },

  themeConfig: {
    logo: { src: '/logo-mark.svg', alt: 'Herald' },
    siteTitle: 'Herald',

    nav: [
      { text: '指南', link: '/guide/introduction', activeMatch: '/guide/' },
      { text: '教程', link: '/tutorials/', activeMatch: '/tutorials/' },
      { text: '工作流', link: '/workflow/', activeMatch: '/workflow/' },
      { text: '架构', link: '/architecture/overview', activeMatch: '/architecture/' },
      { text: '插件', link: '/plugins/', activeMatch: '/plugins/' },
      { text: 'AI', link: '/ai/', activeMatch: '/ai/' },
      { text: 'API', link: '/api/', activeMatch: '/api/' },
      {
        text: '更多',
        items: [
          { text: '消息格式', link: '/reference/message-format' },
          { text: '投递策略', link: '/reference/policy' },
          { text: '参与开发', link: '/reference/development' }
        ]
      }
    ],

    sidebar: {
      '/guide/': [
        {
          text: '开始使用',
          items: [
            { text: '什么是 Herald', link: '/guide/introduction' },
            { text: '为什么选 Herald', link: '/guide/why-herald' },
            { text: '5 分钟快速开始', link: '/guide/quickstart' },
            { text: '调用 API 发送消息', link: '/guide/sending' },
            { text: '核心概念', link: '/guide/concepts' },
            { text: '安装与部署', link: '/guide/installation' },
            { text: '配置与日志', link: '/guide/configuration' },
            { text: '常见问题', link: '/guide/faq' }
          ]
        }
      ],
      '/tutorials/': [
        {
          text: '动手教程',
          items: [
            { text: '教程总览', link: '/tutorials/' },
            { text: '发出第一条通知', link: '/tutorials/first-notification' },
            { text: '接入一个渠道', link: '/tutorials/channels' },
            { text: '路由与投递策略', link: '/tutorials/routing' },
            { text: '写出第一个工作流', link: '/tutorials/workflow-basics' },
            { text: '定时汇总与延迟发送', link: '/tutorials/scheduled-digest' },
            { text: '告警升级与人工确认', link: '/tutorials/approval-escalation' },
            { text: '让 AI 帮你分级与选渠道', link: '/tutorials/ai-triage' },
            { text: '排障：干跑、运行记录与死信', link: '/tutorials/observability' }
          ]
        }
      ],
      '/workflow/': [
        {
          text: '工作流模型',
          items: [
            { text: '工作流总览', link: '/workflow/' },
            { text: '触发器', link: '/workflow/triggers' },
            { text: '表达式与数据流', link: '/workflow/expressions' },
            { text: '运维与调试', link: '/workflow/debugging' }
          ]
        },
        {
          text: '节点手册',
          items: [
            { text: '节点一览', link: '/workflow/nodes/' },
            { text: 'send 发送', link: '/workflow/nodes/send' },
            { text: 'condition 条件', link: '/workflow/nodes/condition' },
            { text: 'switch 多路分支', link: '/workflow/nodes/switch' },
            { text: 'transform 数据映射', link: '/workflow/nodes/transform' },
            { text: 'template 文案渲染', link: '/workflow/nodes/template' },
            { text: 'script 脚本', link: '/workflow/nodes/script' },
            { text: 'loop 循环', link: '/workflow/nodes/loop' },
            { text: 'break 跳出循环', link: '/workflow/nodes/break' },
            { text: 'fanout 扇出', link: '/workflow/nodes/fanout' },
            { text: 'merge 汇合', link: '/workflow/nodes/merge' },
            { text: 'delay 延迟', link: '/workflow/nodes/delay' },
            { text: 'wait-until 定时等待', link: '/workflow/nodes/wait-until' },
            { text: 'error-handler 错误处理', link: '/workflow/nodes/error-handler' }
          ]
        },
        {
          text: '组合与实战',
          items: [{ text: '常见模式配方', link: '/workflow/patterns' }]
        }
      ],
      '/architecture/': [
        {
          text: '架构设计',
          items: [
            { text: '总体架构', link: '/architecture/overview' },
            { text: '可靠投递模型', link: '/architecture/delivery' },
            { text: '插件体系与边界', link: '/architecture/plugins' },
            { text: '存储与部署形态', link: '/architecture/storage' },
            { text: '安全模型', link: '/architecture/security' }
          ]
        }
      ],
      '/plugins/': [
        {
          text: '协议插件',
          items: [
            { text: '插件体系总览', link: '/plugins/' },
            { text: '官方渠道清单', link: '/plugins/official' },
            { text: '社区短信厂商插件', link: '/plugins/sms-community' },
            { text: '开发自己的插件', link: '/plugins/development' },
            { text: 'script-js 运行时参考', link: '/plugins/script-runtime' }
          ]
        }
      ],
      '/ai/': [
        {
          text: 'AI 能力',
          items: [
            { text: 'AI 能力总览', link: '/ai/' },
            { text: 'MCP Server 接入', link: '/ai/mcp' },
            { text: '用自然语言生成工作流', link: '/ai/generation' }
          ]
        }
      ],
      '/api/': [
        {
          text: 'API',
          items: [
            { text: '接入概览', link: '/api/' },
            { text: '完整 API 参考', link: '/api/reference' },
            { text: '错误与重试', link: '/api/errors' }
          ]
        }
      ],
      '/reference/': [
        {
          text: '参考',
          items: [
            { text: '消息格式规范', link: '/reference/message-format' },
            { text: '投递策略规范', link: '/reference/policy' },
            { text: '参与开发', link: '/reference/development' }
          ]
        }
      ]
    },

    socialLinks: [{ icon: 'github', link: repo }],

    editLink: {
      pattern: `${repo}/edit/master/site/:path`,
      text: '在 GitHub 上编辑此页'
    },

    docFooter: { prev: '上一篇', next: '下一篇' },
    outline: { level: [2, 3], label: '本页目录' },
    lastUpdated: { text: '最后更新于' },
    returnToTopLabel: '回到顶部',
    sidebarMenuLabel: '目录',
    darkModeSwitchLabel: '主题',
    lightModeSwitchTitle: '切换到浅色模式',
    darkModeSwitchTitle: '切换到深色模式',

    search: {
      provider: 'local',
      options: {
        translations: {
          button: { buttonText: '搜索文档', buttonAriaLabel: '搜索文档' },
          modal: {
            displayDetails: '显示详情',
            resetButtonTitle: '清除条件',
            backButtonTitle: '返回',
            noResultsText: '没有找到结果',
            footer: {
              selectText: '选择',
              selectKeyAriaLabel: '回车',
              navigateText: '切换',
              navigateUpKeyAriaLabel: '上箭头',
              navigateDownKeyAriaLabel: '下箭头',
              closeText: '关闭',
              closeKeyAriaLabel: 'Esc'
            }
          }
        },
        miniSearch: {
          searchOptions: {
            fuzzy: 0.2,
            prefix: true,
            boost: { title: 4, text: 2, titles: 3 }
          }
        }
      }
    },

    footer: {
      message: '基于 Apache License 2.0 发布',
      copyright: 'Herald · 一呼百应的聚合通知平台'
    }
  }
})
