import type { Theme } from 'vitepress'
import DefaultTheme from 'vitepress/theme'
import Mermaid from './components/Mermaid.vue'
import HomeFlow from './components/HomeFlow.vue'
import './custom.css'

export default {
  extends: DefaultTheme,
  enhanceApp({ app }) {
    app.component('Mermaid', Mermaid)
    app.component('HomeFlow', HomeFlow)
  }
} satisfies Theme
