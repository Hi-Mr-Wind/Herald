-- herald 迁移 v10（PostgreSQL）：插件市场源缓存最近一次识别到的插件清单。
-- 语义：plugins_json 存 []MarketPluginInfo 的 JSON 数组；NULL/空 = 从未识别过。
-- 缓存只影响展示与首屏体验：刷新时整列覆盖，识别失败保留上次内容。
ALTER TABLE plugin_sources ADD COLUMN IF NOT EXISTS plugins_json TEXT;
