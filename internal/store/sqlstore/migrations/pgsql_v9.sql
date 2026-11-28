-- herald 迁移 v9（PostgreSQL）：附件资产库（内容寻址）
-- 时间列以 Unix 毫秒 BIGINT 存储。
-- 语义：id = 'ast_' + sha256 前 32 hex；sha256 唯一（同内容重复上传返回原条目）；
-- name 只是展示名（不含路径），mime 以魔数嗅探为准，文件内容存对象目录（API 层管理）。
-- 幂等：CREATE TABLE / CREATE INDEX IF NOT EXISTS（台账之外再保一层）。

CREATE TABLE IF NOT EXISTS assets (
    id         VARCHAR(40)  PRIMARY KEY,
    sha256     VARCHAR(64)  NOT NULL,
    name       VARCHAR(255) NOT NULL,
    mime       VARCHAR(64)  NOT NULL,
    size       BIGINT       NOT NULL,
    created_at BIGINT       NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_assets_sha256 ON assets (sha256);
CREATE INDEX IF NOT EXISTS idx_assets_created_at ON assets (created_at);
