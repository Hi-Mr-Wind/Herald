-- herald 迁移 v6（PostgreSQL）：消息内容模型扩展（契约 v6）
-- messages 增列 app_id / format / metadata / attachments
-- 幂等唯一约束改造为 (app_id, idempotency_key) 联合唯一
-- 时间列以 Unix 毫秒 BIGINT 存储，布尔以 0/1 INT 存储，JSON 以 TEXT 存储

ALTER TABLE messages ADD COLUMN app_id      VARCHAR(32) NOT NULL DEFAULT '_';
ALTER TABLE messages ADD COLUMN format      VARCHAR(16);
ALTER TABLE messages ADD COLUMN metadata    TEXT;
ALTER TABLE messages ADD COLUMN attachments TEXT;

-- 唯一索引改造。v1 的内联 UNIQUE（idempotency_key VARCHAR(128) UNIQUE）由 PG
-- 自动命名约束 messages_idempotency_key_key（连带同名索引）——先删约束再建联合索引
-- idx_messages_app_idem。NULL 幂等键行为不变（NULLS DISTINCT，多 NULL 允许）
-- 兼容手工库以 idx_messages_idem 建过的单列唯一索引，一并清理（不存在则跳过）
ALTER TABLE messages DROP CONSTRAINT IF EXISTS messages_idempotency_key_key;
DROP INDEX IF EXISTS idx_messages_idem;
CREATE UNIQUE INDEX idx_messages_app_idem ON messages (app_id, idempotency_key);
