-- herald 初始 schema（MySQL >= 8.0）
-- 时间列以 Unix 毫秒 BIGINT 存储，布尔以 0/1 INT 存储，JSON 以 TEXT 存储。
-- 索引字符串列使用 VARCHAR（MySQL TEXT 不能直接进索引）。

CREATE TABLE IF NOT EXISTS messages (
    id              VARCHAR(40)  PRIMARY KEY,
    route_id        VARCHAR(64)  NOT NULL,
    idempotency_key VARCHAR(128) NULL UNIQUE,
    targets         TEXT         NOT NULL,
    payload         TEXT         NOT NULL,
    variables       TEXT         NULL,
    priority        VARCHAR(16)  NOT NULL,
    ttl_s           BIGINT       NOT NULL,
    schedule_at     BIGINT       NULL,
    status          VARCHAR(32)  NOT NULL,
    created_at      BIGINT       NOT NULL,
    updated_at      BIGINT       NOT NULL
);

CREATE TABLE IF NOT EXISTS outbox (
    id              VARCHAR(40)  PRIMARY KEY,
    message_id      VARCHAR(40)  NOT NULL,
    channel_id      VARCHAR(64)  NOT NULL,
    provider_id     VARCHAR(64)  NOT NULL,
    plugin_version  VARCHAR(32)  NOT NULL,
    config_snapshot TEXT         NOT NULL,
    target          VARCHAR(255) NOT NULL,
    status          VARCHAR(32)  NOT NULL,
    attempts        INT          NOT NULL DEFAULT 0,
    max_attempts    INT          NOT NULL,
    next_attempt_at BIGINT       NOT NULL,
    lease_owner     VARCHAR(64)  NULL,
    lease_until     BIGINT       NULL,
    last_error      TEXT         NULL,
    external_id     VARCHAR(255) NULL,
    created_at      BIGINT       NOT NULL,
    updated_at      BIGINT       NOT NULL,
    INDEX idx_outbox_message_id (message_id),
    INDEX idx_outbox_status_next (status, next_attempt_at)
);

CREATE TABLE IF NOT EXISTS delivery_attempts (
    id          VARCHAR(40)  PRIMARY KEY,
    outbox_id   VARCHAR(40)  NOT NULL,
    attempt     INT          NOT NULL,
    started_at  BIGINT       NOT NULL,
    finished_at BIGINT       NOT NULL,
    ok          INT          NOT NULL,
    retryable   INT          NOT NULL,
    error       TEXT         NULL,
    external_id VARCHAR(255) NULL,
    INDEX idx_attempts_outbox_id (outbox_id)
);

CREATE TABLE IF NOT EXISTS channels (
    id          VARCHAR(64)  PRIMARY KEY,
    provider_id VARCHAR(64)  NOT NULL,
    name        VARCHAR(255) NOT NULL,
    config      TEXT         NOT NULL,
    enabled     INT          NOT NULL,
    version     INT          NOT NULL,
    created_at  BIGINT       NOT NULL,
    updated_at  BIGINT       NOT NULL
);

CREATE TABLE IF NOT EXISTS routes (
    id          VARCHAR(64)  PRIMARY KEY,
    name        VARCHAR(255) NOT NULL,
    strategy    VARCHAR(32)  NOT NULL,
    channel_ids TEXT         NOT NULL,
    enabled     INT          NOT NULL,
    version     INT          NOT NULL,
    created_at  BIGINT       NOT NULL,
    updated_at  BIGINT       NOT NULL
);
