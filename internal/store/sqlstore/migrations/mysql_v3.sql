-- herald 迁移 v3（MySQL >= 8.0）：Pipeline 运行持久化（断点续跑）
-- 时间列以 Unix 毫秒 BIGINT 存储，布尔以 0/1 INT 存储，JSON 以 TEXT 存储。
-- 索引字符串列使用 VARCHAR（MySQL TEXT 不能直接进索引）。

CREATE TABLE IF NOT EXISTS runs (
    id          VARCHAR(40)  PRIMARY KEY,
    route_id    VARCHAR(64)  NOT NULL,
    message_id  VARCHAR(40)  NOT NULL,
    spec        TEXT         NULL,
    input       TEXT         NULL,
    status      VARCHAR(32)  NOT NULL,
    error       TEXT         NULL,
    wake_at     BIGINT       NULL,
    lease_owner VARCHAR(64)  NULL,
    lease_until BIGINT       NULL,
    created_at  BIGINT       NOT NULL,
    updated_at  BIGINT       NOT NULL,
    INDEX idx_runs_route_id (route_id),
    INDEX idx_runs_message_id (message_id),
    INDEX idx_runs_status (status)
);

CREATE TABLE IF NOT EXISTS node_runs (
    id          VARCHAR(40)  PRIMARY KEY,
    run_id      VARCHAR(40)  NOT NULL,
    node_id     VARCHAR(128) NOT NULL,
    status      VARCHAR(32)  NOT NULL,
    output      TEXT         NULL,
    error       TEXT         NULL,
    iteration   INT          NOT NULL,
    started_at  BIGINT       NULL,
    finished_at BIGINT       NULL,
    updated_at  BIGINT       NOT NULL,
    INDEX idx_node_runs_run_id (run_id),
    -- UpsertNodeRun 幂等键：(run_id, node_id, iteration)。
    UNIQUE KEY uq_node_runs_key (run_id, node_id, iteration)
);

ALTER TABLE routes ADD COLUMN workflow TEXT NULL;
