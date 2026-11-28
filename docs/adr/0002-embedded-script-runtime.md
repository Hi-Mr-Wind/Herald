# ADR-0002: 嵌入式脚本运行时，官方语言 = JS（goja）

| | |
|---|---|
| 状态 | 已接受 |
| 日期 | 2026-11-25 |

## 背景

L2 插件需要一种"用户写几十行代码就能接自定义协议"的载体。候选：
Go 标准库 plugin、hashicorp/go-plugin、WASM、嵌入式脚本（JS/Lua/Python）。

## 决策

**嵌入式脚本运行时，官方首发 script-js（goja，纯 Go）**：

- 契约先行：`send(msg, cfg, host)`，跨运行时以 JSON 传数据，
  未来加 Starlark/Lua 只是多一个 Runtime 实现；
- 脚本同步语义、无隐式 IO：网络唯一出口是宿主 `host.http`，
  签名走 `host.crypto`，渲染走 `host.render`；能力白名单注入；
- 资源限制：整体超时（Interrupt）+ 步数 + 调用深度 + 输入字节数；
- 真 Python（CPython/CGO 或 pyodide）**不进进程**，需要时走 L3 子进程（gRPC/stdio）。

## 后果

- JS 受众最广、JSON 原生；通知发送是 IO 主导，解释器性能不构成瓶颈
  （脚本按内容 hash 编译缓存）；
- 声明式 HTTP 驱动（零代码）仍是默认路径，脚本是逃生舱 —— 加渠道不必写代码；
- 代价：脚本沙箱是"能力白名单"级而非硬隔离；不可信第三方插件需 L3 进程外（后续）。

## 备选方案

- Go plugin 包（rejected）：仅 Linux、Go 版本强绑定、不可卸载；
- hashicorp/go-plugin（deferred）：适合重型 SDK 类插件，留作 L3；
- WASM/wazero（deferred）：沙箱更强，接口受限，社区编写门槛高；
- Starlark/Lua（deferred）：同一契约的候选第二运行时，按需求排期。
