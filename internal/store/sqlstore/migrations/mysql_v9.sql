-- herald 迁移 v9（MySQL >= 8.0）：附件资产库（内容寻址）
-- 时间列以 Unix 毫秒 BIGINT 存储。
-- 语义：id = 'ast_' + sha256 前 32 hex；sha256 唯一（同内容重复上传返回原条目）；
-- name 只是展示名（不含路径），mime 以魔数嗅探为准，文件内容存对象目录（API 层管理）。
-- 幂等：CREATE TABLE IF NOT EXISTS；MySQL 8 的 CREATE INDEX 无 IF NOT EXISTS，
-- 走 v6/v8 同款普通 DDL + 迁移器"忽略重复错误"（1061 Duplicate key name → 跳过）。

CREATE TABLE IF NOT EXISTS assets (
    id         VARCHAR(40)  PRIMARY KEY,
    sha256     VARCHAR(64)  NOT NULL,
    name       VARCHAR(255) NOT NULL,
    mime       VARCHAR(64)  NOT NULL,
    `size`     BIGINT       NOT NULL,
    created_at BIGINT       NOT NULL
);

CREATE UNIQUE INDEX uq_assets_sha256 ON assets (sha256);
CREATE INDEX idx_assets_created_at ON assets (created_at);
