# Herald 品牌规范

> **Herald —— 一呼百应的聚合通知平台**

## 1. 命名

| 项 | 内容 | 说明 |
|---|---|---|
| 英文名 | **Herald** | 使者 / 通报官：一条消息使命必达、传令四方 |
| 中文名 | **无** | 产品不采用中文名；「号角」仅作图形设计语源 |
| 口号 | 一呼百应的聚合通知平台 | 英文：*One call. Every channel. Delivered.* |
| 代码标识 | `herald` | 模块路径、二进制、环境变量前缀 `HERALD_` |

## 2. 标志

**图形**：号角（宣告）+ 三道声波（送达多渠道）。整体 -8° 上扬 = 消息正在发出去；
中道声波为琥珀色，代表信号 / 主通道。图标底 = 靛紫渐变圆角方块。

**构成**：`图标`（圆角方块 + 号角 + 声波）· `字标`（Herald + 号角）· `口号`。

**文件清单**：

| 文件 | 用途 |
|---|---|
| [icon.svg](icon.svg) | 矢量图标（透明圆角，favicon / 网页嵌入） |
| [icon-512.png](icon-512.png) | 512 位图（头像、应用图标） |
| [favicon.ico](favicon.ico) | 16/32/48 多尺寸 favicon |
| [logo.svg](logo.svg) | 浅底横版锁定稿（矢量源） |
| [logo.png](logo.png) | 浅底横版 2x 位图（README 用） |
| [logo-dark.svg](logo-dark.svg) | 深底横版（矢量源，透明底） |
| [logo-dark.png](logo-dark.png) | 深底横版 2x 位图，底色 `#0D1117` = GitHub 深色主题 |

**使用规则**：

- 图标最小 24px；锁定稿最小宽度 ≥ 160px；四周留白 ≥ 图标高度的 1/8；
- README 深浅主题切换用 `<picture>`；其他深色场景用 `logo-dark.svg`（透明底）；
- 禁止：拉伸变形、替换琥珀色、加阴影 / 描边、在花底上放浅底版、重排字标与口号的相对位置。

README 顶部横幅：

```html
<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/brand/logo-dark.png">
    <img src="docs/brand/logo.png" alt="Herald —— 一呼百应的聚合通知平台" width="560">
  </picture>
</p>
```

## 3. 色板

| 角色 | 色值 | 用途 |
|---|---|---|
| Indigo | `#4F46E5` | 主色（图标渐变起点、「号角」字样） |
| Violet | `#7C3AED` | 主色（图标渐变终点） |
| Amber | `#FBBF24` | 强调 / 信号（中道声波、状态高亮） |
| Ink | `#0F172A` | 浅底正文 |
| Slate | `#64748B` | 浅底次级文字（口号） |
| 深底 | `#0D1117`（GitHub）/ `#0B1020`（产品内） | 深色背景 |
| 深底文字 | `#F8FAFC` / `#94A3B8` / `#A5B4FC` | 标题 / 口号 / 「号角」 |

## 4. 字体

| 场景 | 字体 |
|---|---|
| 英文 | Inter（回退 Segoe UI / system-ui） |
| 中文 | 思源黑体 Noto Sans SC（回退 Microsoft YaHei） |

渲染稿以 Segoe UI 代打。对外发布前把字标转曲（或嵌入字体），
避免目标机器缺字体导致 `logo.svg` 文字错位。

## 5. 站点与管理台

- 文档站用 `site/public/logo.svg` 与 `logo-mark.svg`，色板与上表一致；
- Web 管理台用 `web/public/favicon.svg`，主色 `#4F46E5`；
- 改动图标后需在 `web/` 下 `npm run build` 重建内嵌资源，再编译主程序。
