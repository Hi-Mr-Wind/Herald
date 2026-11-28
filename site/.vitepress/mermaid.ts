import type MarkdownIt from 'markdown-it'

/**
 * 把 ```mermaid 代码块渲染成 <Mermaid> 组件（客户端渲染）。
 *
 * 不依赖第三方 VitePress 插件：mermaid 只在浏览器端动态 import，
 * 避免 SSR 阶段访问 window；构建产物里保留原始图表源码。
 */
export function mermaidPlugin(md: MarkdownIt) {
  // 行内代码里常出现 Go 模板语法（{{ .payload.title }}）。Vue 的模板编译器会把
  // {{ ... }} 当成插值表达式而报错，给 <code> 加 v-pre 让它按原样输出。
  md.renderer.rules.code_inline = (tokens, idx) =>
    `<code v-pre>${md.utils.escapeHtml(tokens[idx].content)}</code>`

  const defaultFence = md.renderer.rules.fence

  md.renderer.rules.fence = (tokens, idx, options, env, self) => {
    const token = tokens[idx]
    const info = token.info.trim().split(/\s+/)[0]

    if (info === 'mermaid') {
      const graph = encodeURIComponent(token.content)
      return `<Mermaid graph="${graph}" />\n`
    }

    if (defaultFence) {
      return defaultFence(tokens, idx, options, env, self)
    }
    return self.renderToken(tokens, idx, options)
  }
}
