---
title: 安装与部署
description: 源码运行、编译单文件二进制、容器化与反向代理；数据库、插件目录与首次登录的安全注意事项。
---

# 安装与部署

> Herald 的部署单元是**一条二进制 + 一个数据库**。前端资源编译进二进制，控制台与 API 同端口。

## 1. 环境要求

| 组件 | 要求 | 说明 |
|---|---|---|
| Go | 1.27+ | 仅编译需要；运行二进制不需要 |
| PostgreSQL | 9.5+ | 一等支持 |
| MySQL | ≥ 8.0 | 兼容目标；并发取活依赖 `SKIP LOCKED` |
| Redis | 可选 | 多实例共享限流/熔断状态与 hosted 广播；单实例不需要 |
| 内存 / 磁盘 | 按量 | 消息与投递记录会持续增长，规划好保留策略 |

## 2. 方式一：源码运行（开发与试跑）

```bash
git clone <repo> && cd herald

cp config.example.toml config.toml
# 编辑 config.toml 的 [db] 两行

go run ./cmd/herald
```

启动时自动迁移表结构，并加载 `plugins.dir`（默认 `./plugins`）下的插件。

## 3. 方式二：编译单文件二进制

```bash
# 先构建前端（改了 web/ 才需要）
cd web && npm install && npm run build && cd ..

go build -trimpath -ldflags "-s -w" -o herald ./cmd/herald
```

产物只有一个可执行文件（前端已内嵌）。运行：

```bash
./herald --config /etc/herald/config.toml
```

::: tip 交叉编译
Go 的静态编译让 `GOOS=linux GOARCH=amd64 go build` 得到的二进制可以直接扔进任意 Linux 容器或虚拟机。
:::

## 4. 方式三：容器

仓库不附带官方镜像，但一条二进制足以自己打：

```dockerfile
FROM golang:1.27 AS build
WORKDIR /src
COPY . .
RUN cd web && npm ci && npm run build
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /herald ./cmd/herald

FROM gcr.io/distroless/static-debian12
COPY --from=build /herald /herald
COPY plugins /plugins
EXPOSE 8080
ENTRYPOINT ["/herald", "--config", "/etc/herald/config.toml"]
```

容器里的配置建议用环境变量（配置文件优先级更高，两者可以混用）：

```bash
docker run -p 8080:8080 \
  -e HERALD_DB_DRIVER=postgres \
  -e HERALD_DB_DSN='postgres://herald:pass@db:5432/herald?sslmode=disable' \
  -e HERALD_ADDR=:8080 \
  herald:latest
```

::: warning 插件目录要一起进镜像
`plugins.dir` 默认是 `./plugins`。容器里如果没把 `plugins/` 复制进去，启动后渠道列表会是空的——这是最常见的部署事故。
:::

## 5. 数据库准备

PostgreSQL：

```sql
CREATE ROLE herald LOGIN PASSWORD 'change-me';
CREATE DATABASE herald OWNER herald;
```

MySQL：

```sql
CREATE DATABASE herald CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
CREATE USER 'herald'@'%' IDENTIFIED BY 'change-me';
GRANT ALL PRIVILEGES ON herald.* TO 'herald'@'%';
```

授权只需该库的读写与 DDL 权限（启动时迁移）。生产环境不要用超级用户。

## 6. 反向代理与 HTTPS

Herald 自身只监听 HTTP。生产部署通常在 Nginx / Caddy / 云负载均衡后面终止 TLS：

```nginx
server {
    listen 443 ssl;
    server_name notify.example.com;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
    }

    # SSE / WebSocket 需要长连接
    location /sse/ {
        proxy_pass http://127.0.0.1:8080;
        proxy_buffering off;
        proxy_read_timeout 3600s;
    }
    location /ws/ {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
    }
}
```

## 7. 首次登录与安全加固

1. 用 `admin / 123456` 登录，**立即改密**（首登强制）；
2. 为业务系统签发 API key（`POST /v1/admin/api-keys`），不要共用管理员会话；
3. 把 `config.toml` 权限设为 `600`，密钥走配置文件或环境变量，不要写命令行；
4. 检查 `auth.master_key`：非空时启用 Bearer 主密钥鉴权（适合服务间调用）；
5. 按[安全模型](/architecture/security)的硬化清单过一遍：数据库最小权限、网络分段、日志保留、SSRF 白名单。

## 8. 升级

- 表结构迁移在启动时自动执行，向前兼容；
- 升级步骤：替换二进制 → 重启 → 看启动日志有没有迁移报错；
- 插件独立于二进制：`POST /v1/admin/plugins` 安装新版本即可热升级，在途投递仍绑定旧版本快照。

## 9. 常见部署问题

| 现象 | 原因 | 处理 |
|---|---|---|
| 启动报找不到配置文件 | 用了 `--config` 但路径错 | 用绝对路径；或放到工作目录命名 `config.toml` |
| 迁移失败 `permission denied` | 数据库账号无 DDL 权限 | 授予建表/改表权限 |
| 控制台 404 | 用了旧的前端产物 | `cd web && npm run build` 后重新编译二进制 |
| SSE 连不上、几秒断开 | 反向代理缓冲/超时 | 关闭 `proxy_buffering`，放大 `proxy_read_timeout` |
| 多实例下限流不准 | 没启用 Redis | 配置 `[redis] addr`，各实例共享状态 |
| 定时任务重复触发 | 多实例各自计时 | 单实例部署，或外部调度器调 `api` 路由 |

## 下一步

- 配置项全表：[配置与日志](/guide/configuration)
- 多实例与存储细节：[存储与部署形态](/architecture/storage)
- 上线前检查：[安全模型](/architecture/security)
