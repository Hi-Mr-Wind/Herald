<script setup lang="ts">
import { onMounted, ref, watch, nextTick } from 'vue'
import { useData } from 'vitepress'

const props = defineProps<{ graph: string }>()

const el = ref<HTMLElement | null>(null)
const { isDark } = useData()
const failed = ref(false)
let renderId = 0

async function render() {
  if (!el.value) return
  const id = ++renderId
  try {
    const mermaid = (await import('mermaid')).default
    mermaid.initialize({
      startOnLoad: false,
      securityLevel: 'loose',
      theme: isDark.value ? 'dark' : 'default',
      fontFamily:
        "Inter, 'Noto Sans SC', 'Microsoft YaHei', system-ui, -apple-system, sans-serif",
      themeVariables: {
        primaryColor: '#EEF2FF',
        primaryBorderColor: '#4F46E5',
        lineColor: '#64748B',
        fontFamily:
          "Inter, 'Noto Sans SC', 'Microsoft YaHei', system-ui, -apple-system, sans-serif"
      }
    })
    const { svg } = await mermaid.render(`mermaid-${id}`, decodeURIComponent(props.graph))
    if (id !== renderId || !el.value) return
    el.value.innerHTML = svg
  } catch (err) {
    failed.value = true
    // 图表出错时不要让整页崩掉：保留源码文本
    if (el.value) {
      el.value.textContent = decodeURIComponent(props.graph)
    }
    console.warn('[mermaid] render failed', err)
  }
}

onMounted(async () => {
  await nextTick()
  render()
})

watch(isDark, () => {
  failed.value = false
  render()
})
</script>

<template>
  <div class="mermaid-block">
    <div ref="el" class="mermaid-canvas" :class="{ 'is-failed': failed }" />
  </div>
</template>

<style scoped>
.mermaid-block {
  margin: 20px 0;
  padding: 16px;
  border: 1px solid var(--vp-c-divider);
  border-radius: 10px;
  background: var(--vp-c-bg-soft);
  overflow-x: auto;
}

.mermaid-canvas {
  display: flex;
  justify-content: center;
  min-height: 40px;
}

.mermaid-canvas :deep(svg) {
  max-width: 100%;
  height: auto;
}

.mermaid-canvas.is-failed {
  display: block;
  font-family: var(--vp-font-family-mono);
  font-size: 13px;
  white-space: pre-wrap;
  color: var(--vp-c-text-2);
}
</style>
