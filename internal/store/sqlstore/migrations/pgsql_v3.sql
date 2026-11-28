-- herald 迁移 v3（PostgreSQL）：Pipeline 运行持久化（断点续跑）
-- 时间列以 Unix 毫秒 BIGINT 存储，布尔以 0/1 INT 存储，JSON 以 TEXT 存储。

CREATE TABLE IF NOT EXISTS runs (
    id          VARCHAR(40)  PRIMARY KEY,
    route_id    VARCHAR(64)  NOT NULL,
    message_id  VARCHAR(40)  NOT NULL,
    spec        TEXT,
    input       TEXT,
    status      VARCHAR(32)  NOT NULL,
    error       TEXT,
    wake_at     BIGINT,
    lease_owner VARCHAR(64),
    lease_until BIGINT,
    created_at  BIGINT       NOT NULL,
    updated_at  BIGINT       NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_runs_route_id   ON runs (route_id);
CREATE INDEX IF NOT EXISTS idx_runs_message_id ON runs (message_id);
CREATE INDEX IF NOT EXISTS idx_runs_status     ON runs (status);

CREATE TABLE IF NOT EXISTS node_runs (
    id          VARCHAR(40)  PRIMARY KEY,
    run_id      VARCHAR(40)  NOT NULL,
    node_id     VARCHAR(128) NOT NULL,
    status      VARCHAR(32)  NOT NULL,
    output      TEXT,
    error       TEXT,
    iteration   INT          NOT NULL,
    started_at  BIGINT,
    finished_at BIGINT,
    updated_at  BIGINT       NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_node_runs_run_id ON node_runs (run_id);

-- UpsertNodeRun 幂等键：(run_id, node_id, iteration)。
CREATE UNIQUE INDEX IF NOT EXISTS uq_node_runs_key ON node_runs (run_id, node_id, iteration);

ALTER TABLE routes ADD COLUMN workflow TEXT;
