-- herald 迁移 v4（PostgreSQL）：消息历史 + 审计留痕（policy-spec §8）
-- 时间列以 Unix 毫秒 BIGINT 存储，布尔以 0/1 INT 存储，JSON 以 TEXT 存储。

CREATE TABLE IF NOT EXISTS audit_events (
    id          VARCHAR(40)  PRIMARY KEY,
    at          BIGINT       NOT NULL,
    actor       VARCHAR(64)  NOT NULL,
    action      VARCHAR(64)  NOT NULL,
    target_type VARCHAR(32)  NOT NULL,
    target_id   VARCHAR(64)  NOT NULL,
    detail      TEXT
);

CREATE INDEX IF NOT EXISTS idx_audit_events_action    ON audit_events (action);
CREATE INDEX IF NOT EXISTS idx_audit_events_target_id ON audit_events (target_id);

-- 消息历史页按 created_at 新→旧排序/分页。
CREATE INDEX IF NOT EXISTS idx_messages_created_at ON messages (created_at);
