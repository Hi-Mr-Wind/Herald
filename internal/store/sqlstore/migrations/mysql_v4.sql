-- herald 迁移 v4（MySQL >= 8.0）：消息历史 + 审计留痕（policy-spec §8）
-- 时间列以 Unix 毫秒 BIGINT 存储，布尔以 0/1 INT 存储，JSON 以 TEXT 存储。
-- 索引字符串列使用 VARCHAR（MySQL TEXT 不能直接进索引）。
-- 普通 CREATE INDEX：迁移台账保证每个版本只执行一次。

CREATE TABLE IF NOT EXISTS audit_events (
    id          VARCHAR(40)  PRIMARY KEY,
    at          BIGINT       NOT NULL,
    actor       VARCHAR(64)  NOT NULL,
    action      VARCHAR(64)  NOT NULL,
    target_type VARCHAR(32)  NOT NULL,
    target_id   VARCHAR(64)  NOT NULL,
    detail      TEXT         NULL,
    INDEX idx_audit_events_action (action),
    INDEX idx_audit_events_target_id (target_id)
);

CREATE INDEX idx_messages_created_at ON messages (created_at);
