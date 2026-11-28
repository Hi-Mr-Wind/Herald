-- herald 迁移 v6（MySQL >= 8.0）：消息内容模型扩展（契约 v6）
-- messages 增列 app_id / format / metadata / attachments
-- 幂等唯一索引改造为 (app_id, idempotency_key) 联合唯一
-- 时间列以 Unix 毫秒 BIGINT 存储，布尔以 0/1 INT 存储，JSON 以 TEXT 存储
-- 普通 DDL：迁移台账保证每个版本只执行一次

ALTER TABLE messages
    ADD COLUMN app_id      VARCHAR(32) NOT NULL DEFAULT '_',
    ADD COLUMN format      VARCHAR(16) NULL,
    ADD COLUMN metadata    TEXT        NULL,
    ADD COLUMN attachments TEXT        NULL;

-- 唯一索引改造。v1 的内联 UNIQUE（idempotency_key VARCHAR(128) NULL UNIQUE）
-- 自动生成同列名唯一索引 idempotency_key —— 删除后建联合唯一 idx_messages_app_idem
-- NULL 幂等键行为不变（唯一索引允许多 NULL）
ALTER TABLE messages DROP INDEX idempotency_key;

CREATE UNIQUE INDEX idx_messages_app_idem ON messages (app_id, idempotency_key);
