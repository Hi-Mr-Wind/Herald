-- herald 迁移 v8（PostgreSQL）：查询索引补齐（长列表 / 大查询性能）
-- 时间列以 Unix 毫秒 BIGINT 存储。
-- 幂等：CREATE INDEX IF NOT EXISTS（台账之外再保一层，手工库预建同名索引也不炸）。
-- 索引清单（表 × 列 → 服务的查询）：
--   outbox(status, next_attempt_at)   → Claim 认领热路径（pending 且到期 / 租约过期回收）
--   outbox(message_id)                → 消息明细投递加载、级联删除、状态重算
--   outbox(updated_at)                → 告警统计窗口扫描（DeliveryStatsSince）、死信列表排序
--   messages(route_id, created_at)    → 消息历史按路由过滤 + created_at 新→旧分页
--   messages(status)                  → 消息历史按状态过滤
--   messages(created_at)              → 无过滤列表 / 保留策略候选扫描（created_at 排序）
--   delivery_attempts(outbox_id)      → 明细加载、级联删除
--   runs(route_id, created_at)        → ListRunsPage 按路由分页（created_at 新→旧）
--   runs(created_at)                  → 保留策略候选扫描
--   node_runs(run_id)                 → 运行明细节点加载
--   audit_events(at)                  → 审计分页（at 新→旧）
--   sessions(expires_at)              → 过期会话清理（DELETE ... WHERE expires_at < ?）
-- messages(app_id, idempotency_key) 已有唯一索引 idx_messages_app_idem（v6），按契约跳过。

CREATE INDEX IF NOT EXISTS idx_outbox_status_next ON outbox (status, next_attempt_at);
CREATE INDEX IF NOT EXISTS idx_outbox_message_id  ON outbox (message_id);
CREATE INDEX IF NOT EXISTS idx_outbox_updated_at  ON outbox (updated_at);

CREATE INDEX IF NOT EXISTS idx_messages_route_created ON messages (route_id, created_at);
CREATE INDEX IF NOT EXISTS idx_messages_status        ON messages (status);
CREATE INDEX IF NOT EXISTS idx_messages_created_at    ON messages (created_at);

CREATE INDEX IF NOT EXISTS idx_attempts_outbox_id ON delivery_attempts (outbox_id);

CREATE INDEX IF NOT EXISTS idx_runs_route_created ON runs (route_id, created_at);
CREATE INDEX IF NOT EXISTS idx_runs_created_at    ON runs (created_at);

CREATE INDEX IF NOT EXISTS idx_node_runs_run_id ON node_runs (run_id);

CREATE INDEX IF NOT EXISTS idx_audit_events_at ON audit_events (at);

CREATE INDEX IF NOT EXISTS idx_sessions_expires_at ON sessions (expires_at);
