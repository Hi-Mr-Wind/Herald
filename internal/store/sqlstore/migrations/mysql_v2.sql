-- herald 迁移 v2（MySQL >= 8.0）：策略快照与 failover 序号
-- 时间列以 Unix 毫秒 BIGINT 存储，布尔以 0/1 INT 存储，JSON 以 TEXT 存储。

ALTER TABLE messages ADD COLUMN policy TEXT NULL;

ALTER TABLE outbox ADD COLUMN seq INT NOT NULL DEFAULT 0;

ALTER TABLE routes MODIFY strategy TEXT NOT NULL;
