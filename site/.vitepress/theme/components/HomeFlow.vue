<script setup lang="ts">
const steps = [
  { key: 'API', title: '一次调用', desc: 'POST /v1/notify\n只传 route_id', tone: 'indigo' },
  { key: 'ROUTE', title: '工作流编排', desc: '条件 · 循环 · 延迟\n分支 · 汇合', tone: 'violet' },
  { key: 'OUTBOX', title: '事务性 outbox', desc: '重试 · 退避\n死信 · 幂等', tone: 'amber' },
  { key: 'PLUGIN', title: '渠道插件', desc: '钉钉 · 飞书 · 邮件\nWebhook · MQTT · SSE', tone: 'emerald' },
  { key: 'DELIVERED', title: '可靠送达', desc: '每次尝试可查\n失败可重放', tone: 'sky' }
]
</script>

<template>
  <div class="home-flow">
    <div v-for="(s, i) in steps" :key="s.key" class="flow-item">
      <div class="flow-card" :class="`tone-${s.tone}`">
        <span class="flow-key">{{ s.key }}</span>
        <strong class="flow-title">{{ s.title }}</strong>
        <span class="flow-desc">{{ s.desc }}</span>
      </div>
      <span v-if="i < steps.length - 1" class="flow-arrow" aria-hidden="true">→</span>
    </div>
  </div>
</template>

<style scoped>
.home-flow {
  display: flex;
  align-items: stretch;
  justify-content: center;
  gap: 10px;
  flex-wrap: wrap;
  margin: 8px 0 4px;
}

.flow-item {
  display: flex;
  align-items: center;
  gap: 10px;
}

.flow-card {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 132px;
  padding: 12px 14px;
  border-radius: 12px;
  border: 1px solid var(--vp-c-divider);
  border-top: 3px solid var(--flow-color, var(--vp-c-brand-1));
  background: var(--vp-c-bg-soft);
  transition: transform 0.2s ease, box-shadow 0.2s ease;
}

.flow-card:hover {
  transform: translateY(-2px);
  box-shadow: 0 8px 24px rgba(79, 70, 229, 0.12);
}

.flow-key {
  font-size: 10px;
  letter-spacing: 0.12em;
  font-weight: 700;
  color: var(--flow-color, var(--vp-c-brand-1));
}

.flow-title {
  font-size: 14px;
  color: var(--vp-c-text-1);
}

.flow-desc {
  font-size: 12px;
  line-height: 1.5;
  color: var(--vp-c-text-3);
  white-space: pre-line;
}

.flow-arrow {
  color: var(--vp-c-text-3);
  font-size: 16px;
}

.tone-indigo {
  --flow-color: #4f46e5;
}
.tone-violet {
  --flow-color: #7c3aed;
}
.tone-amber {
  --flow-color: #d97706;
}
.tone-emerald {
  --flow-color: #059669;
}
.tone-sky {
  --flow-color: #0284c7;
}

@media (max-width: 720px) {
  .flow-arrow {
    display: none;
  }
  .flow-item {
    width: 100%;
  }
  .flow-card {
    width: 100%;
  }
}
</style>
