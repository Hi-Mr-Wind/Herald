-- herald 迁移 v5（MySQL >= 8.0）：管理面五表（用户 / 会话 / API Key / 设置 / 插件市场源）
-- 时间列以 Unix 毫秒 BIGINT 存储，布尔以 0/1 INT 存储，JSON 以 TEXT 存储。
-- 索引字符串列使用 VARCHAR（MySQL TEXT 不能直接进索引）。
-- key / value 是 MySQL 保留字，列名用反引号引用。

CREATE TABLE IF NOT EXISTS users (
    username             VARCHAR(64)  PRIMARY KEY,
    password_hash        VARCHAR(255) NOT NULL,
    must_change_password INT          NOT NULL,
    created_at           BIGINT       NOT NULL,
    updated_at           BIGINT       NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
    token_hash VARCHAR(64) PRIMARY KEY,
    username   VARCHAR(64) NOT NULL,
    expires_at BIGINT      NOT NULL,
    created_at BIGINT      NOT NULL,
    INDEX idx_sessions_username (username)
);

CREATE TABLE IF NOT EXISTS api_keys (
    id           VARCHAR(40)  PRIMARY KEY,
    name         VARCHAR(64)  NOT NULL,
    key_hash     VARCHAR(64)  NOT NULL,
    key_prefix   VARCHAR(16)  NOT NULL,
    revoked      INT          NOT NULL,
    created_at   BIGINT       NOT NULL,
    last_used_at BIGINT       NULL,
    UNIQUE KEY uq_api_keys_key_hash (key_hash)
);

CREATE TABLE IF NOT EXISTS settings (
    `key`      VARCHAR(64) PRIMARY KEY,
    `value`    TEXT        NOT NULL,
    updated_at BIGINT      NOT NULL
);

CREATE TABLE IF NOT EXISTS plugin_sources (
    id              VARCHAR(40)  PRIMARY KEY,
    url             TEXT         NOT NULL,
    host            VARCHAR(16)  NOT NULL,
    owner           VARCHAR(128) NOT NULL,
    repo            VARCHAR(128) NOT NULL,
    last_error      TEXT         NOT NULL,
    last_checked_at BIGINT       NULL,
    created_at      BIGINT       NOT NULL
);
