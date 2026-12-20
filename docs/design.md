# Design Document — MCPProxy

- 文档版本：1.0
- 日期：2026-12-20
- 关联文档：`requirements.md`、`tasks.md`

## Overview

MCPProxy 是一个基于 Go 与 Wails v3 的本机桌面应用，用来把多个 Agent 对同一个 MCP 服务器的连接汇聚到一个共享上游实例上。每个配置的服务器在 `http://127.0.0.1:<port>/<mcpname>/mcp` 暴露 Streamable HTTP 双时代端点：Legacy 2025-era 客户端通过 `initialize` 进入各自的下游会话，Modern 2026-07-28 客户端以无会话方式逐请求访问；上游支持 stdio 子进程与 Streamable HTTP 服务器。

核心设计取舍如下：

1. **每个服务器只有一个上游实例**：首个需要它的请求触发懒启动；stdio 服务器只有一个受管子进程，HTTP 服务器只有一个受管逻辑会话；崩溃后自动重启，手动停止或禁用则不再懒启动。
2. **消息级透明中转**：按原始 JSON-RPC 方法、参数、结果与错误转发，保留未知/扩展方法；只在握手、会话、请求 ID、进度令牌、取消、订阅与日志路由处做必要处理，不把代理做成按工具/资源语义重新注册的网关。
3. **双时代但按共同时代直通**：下游 `/mcp` 同时接收 Legacy 与 Modern；每个上游实例按 `protocol` 配置（默认 `auto`，优先探测并使用 `2026-07-28`，否则回退 Legacy）锁定一个协议时代，不做 Legacy 与 Modern 之间的语义翻译。
4. **Legacy 语义化初始化缓存**：上游只初始化一次，缓存 `capabilities`、`serverInfo`、`instructions` 等字段；每个下游 `initialize` 由代理按该客户端的版本协商结果应答并改写 `protocolVersion`，`notifications/initialized` 只向上游发送一次。
5. **可观测但不落盘**：日志与请求审计只保存在每实例 200 条的内存环形缓冲中；CPU/内存来自 gopsutil；Monitor 历史、图表与磁盘日志不在首版范围。
6. **仅本机、无鉴权、强来源校验**：仅监听 `127.0.0.1`，校验 `Host` 与 `Origin`，请求体上限 4 MiB，管理操作只经 Wails 进程内绑定。

技术栈基线：Go 1.26+、Wails v3.1.0、官方 Go MCP SDK v1.9.x、gopsutil v4、Vue 3 + TypeScript + Vite、Naive UI。Windows 11 x64 为验收平台；Linux 与 macOS 保持跨平台抽象并文档化构建方式。

## System Architecture

### Component Map

| Component ID | Name | Type | Responsibility | Interfaces With |
|---|---|---|---|---|
| COMP-1 | Core Engine | Service | 组合根与协调器：把 HTTP Proxy Handler、Upstream Manager、Protocol Engine、Telemetry Service 与 Config Manager 连接起来；提供启动、停止、配置热应用、快照与退出编排 | COMP-2、COMP-3、COMP-4、COMP-5、COMP-6、COMP-7 |
| COMP-2 | HTTP Proxy Handler | Handler | 监听 `127.0.0.1:<port>`；校验 Host/Origin/体积/方法/路径；按 `/mcpname/mcp` 路由；识别协议时代；实现 Legacy 有会话与 Modern 无会话 Streamable HTTP 语义及 SSE 流 | COMP-1、COMP-3、COMP-4、COMP-6 |
| COMP-3 | Upstream Manager | Service | 每服务器实例的状态机与生命周期：懒启动单飞、常驻、手动启停、崩溃退避重启、能力指纹比较、stdio 子进程与 HTTP 上游连接器管理 | COMP-1、COMP-4、COMP-5、COMP-6 |
| COMP-4 | Protocol Engine | Component | 协议版本与时代常量、探测与协商、初始化语义缓存与改写、JSON-RPC 编解码与换行分帧、请求 ID/进度令牌重映射、订阅与日志过滤、头部校验与错误映射 | COMP-1、COMP-2、COMP-3 |
| COMP-5 | Config Manager | Service | 定位/加载/严格校验/展开 `${VAR}`/原子保存 JSON 配置；计算默认值合并与配置差异；维护监听端口热切换的预检 | COMP-1、COMP-3、COMP-7 |
| COMP-6 | Telemetry Service | Service | 采集 CPU/内存与实例计数；维护日志与请求审计环形缓冲、脱敏与截断；批量发布事件；处理清除/开关操作 | COMP-1、COMP-2、COMP-3、COMP-7 |
| COMP-7 | Desktop Shell Service | Service | Wails 应用、主窗口、系统托盘、单实例锁、开机自启、`--config`/`--hidden` 参数、进程生命周期接入、Wails 绑定与事件出口 | COMP-1、COMP-5、COMP-6、COMP-8 |
| COMP-8 | Web UI Component | Component | Vue 3 + TypeScript + Naive UI 管理面板：运行概览、实例控制、配置增删改与校验展示、日志/审计、设置与托盘相关状态展示 | COMP-7 |

### High-Level Architecture Diagram

```text
┌──────────────────────────────────── MCPProxy Desktop App (single process) ────────────────────────────────────┐
│                                                                                                              │
│   ┌──────────────────────────────┐   Wails bindings / events   ┌──────────────────────────────────────────┐  │
│   │ COMP-8 Web UI Component      │◄────────────────────────────►│ COMP-7 Desktop Shell Service             │  │
│   │ Vue 3 + TS + Naive UI        │                              │ Wails v3 window · tray · autostart       │  │
│   └──────────────────────────────┘                              │ single-instance · --config · --hidden    │  │
│                                                                 └───────────────────┬──────────────────────┘  │
│                                                                                     │                         │
│   ┌─────────────────────────────────────────────────────────────────────────────────▼──────────────────────┐  │
│   │ COMP-1 Core Engine                                                                                     │  │
│   │  lifecycle orchestration · config hot apply · snapshot · events · graceful shutdown                   │  │
│   └───────┬───────────────────────────────┬──────────────────────────────────┬───────────────────────────┘  │
│           │                               │                                  │                              │
│   ┌───────▼────────────────┐   ┌──────────▼───────────────┐   ┌──────────────▼──────────────┐               │
│   │ COMP-2 HTTP Proxy      │   │ COMP-3 Upstream Manager  │   │ COMP-5 Config Manager       │               │
│   │ Handler                │   │ per-server supervisor    │   │ JSON · ${VAR} · atomic save │               │
│   │ 127.0.0.1:<port>       │   │ single-flight · backoff  │   │ diff · preflight bind       │               │
│   │ legacy + modern        │   │ fingerprint comparison   │   └─────────────────────────────┘               │
│   └───────┬────────────────┘   └──────────┬───────────────┘                                                   │
│           │                               │                                                                   │
│   ┌───────▼───────────────────────────────▼─────────────────────────────────────────────────────────────┐     │
│   │ COMP-4 Protocol Engine  +  COMP-6 Telemetry Service                                                 │     │
│   │ era detection · version negotiation · init semantic cache · ID/progress remap · routing             │     │
│   │ stdio framing · HTTP headers · errors    |    gopsutil metrics · 200-entry log/audit rings · events   │     │
│   └───────┬──────────────────────────────────────────────┬──────────────────────────────────────────────┘     │
│           │                                              │                                                    │
└───────────┼──────────────────────────────────────────────┼────────────────────────────────────────────────────┘
            │ stdio (newline JSON-RPC) or Streamable HTTP  │ Streamable HTTP (downstream)
            ▼                                              ▼
   ┌──────────────────────┐                     ┌──────────────────────────────────────┐
   │ Upstream MCP Server  │                     │ Agent / MCP Client (one or many)      │
   │ one instance/server  │                     │ POST|GET|DELETE /<mcpname>/mcp        │
   └──────────────────────┘                     └──────────────────────────────────────┘
```

### Design Principles

- **组合根隔离**：COMP-7 只负责桌面外壳与绑定；COMP-1 以下不导入 Wails。核心代理可在测试中直接启动 HTTP 监听器与测试夹具，不依赖 WebView。
- **每服务器单一所有权**：COMP-3 对每个服务器持有唯一 `instanceRunner`；任何启动路径都必须先经过该 runner 的单飞 `ensureRunning`，从根本上避免两个下游请求并发拉起两个进程。
- **锁内不做 IO**：注册表与映射表使用短临界区；进程读写、HTTP 请求、SSE 写入与事件发送都在锁外完成。
- **原始消息优先**：未知方法、扩展字段、错误 `data` 一律透传；代理只修改必须修改的字段（结果 ID、进度令牌、协商版本）。
- **失败显式且不放大副作用**：任何上游失败都让在飞请求以 JSON-RPC 错误结束，不自动重放；恢复只重建上游连接与状态，不重发业务请求。
- **有界内存**：日志、审计、摘要、SSE 事件缓冲与待处理映射都有上限或显式清理路径。

### System Boundaries

**In Scope：** 桌面托盘应用；自定义 JSON 配置与 UI 热应用；双时代下游 Streamable HTTP；stdio 与 HTTP 上游；每服务器单实例共享；懒启动、常驻、崩溃重启与能力指纹；Legacy 初始化语义缓存与下游会话；消息级透明中转；唯一在飞上游主动请求策略；gopsutil 指标、内存日志/审计；Windows 11 验收与跨平台抽象及构建说明。

**Out of Scope：** 非回环监听、鉴权、TLS、HTTP 管理 API；HTTP+SSE（2024-11-05）上下游；Legacy/Modern 相互翻译；`mcpServers` 导入；无头 CLI 运行模式；持久化日志/审计/历史图表；每服务器多进程池；工具聚合、过滤、重命名、权限控制；OAuth 交互流程；Linux/macOS 首版运行验收。

### Confirmed Decision Baseline

| 决策项 | 结论 |
|---|---|
| 路线 | 自行开发，参考现有开源实现，不复用其代码或依赖 |
| 协议 | 双时代兼容：Legacy 2025-era + Modern 2026-07-28；按共同协议时代直通 |
| 上游传输 | stdio + HTTP（仅 Streamable HTTP 双时代） |
| 技术栈 | Go + Wails v3 + 系统托盘；Vue 3 + TypeScript + Naive UI；官方 Go MCP SDK、gopsutil v4 |
| 生命周期 | 懒启动 + 常驻 + 崩溃自动重启（退避 1s 起、倍率 2、上限 30s，稳定 60s 重置） |
| 安全边界 | 仅 `127.0.0.1`、无鉴权、Host/Origin 校验、4 MiB 请求体上限 |
| 上游时代 | 每服务器 `protocol`：`auto` 优先探测并使用 Modern，可显式锁定 Legacy 版本 |
| 初始化缓存 | 语义缓存 + 按下游协商改写 `protocolVersion`；`notifications/initialized` 只向上游发一次 |
| 下游会话 | Legacy 有会话（`Mcp-Session-Id`、GET SSE、DELETE）；Modern 无会话（仅 POST） |
| 请求转发 | 消息级透明中转；ID 与 `progressToken` 重映射；下游断开按协议取消上游请求 |
| 上游主动请求 | 仅唯一在飞请求且该客户端具备对应能力时转发，否则立即拒绝 |
| 配置 | 自定义统一 schema；用户配置目录 + `--config`；`${VAR}` 展开；禁用开关；每服务器超时/退避覆写；UI 保存即校验并热应用 |
| 默认值 | 端口 8765；启动与握手超时 30s；请求超时 0（不限制）；审计/日志每实例 200 条且不落盘；中文界面；自启默认关闭 |
| 崩溃后的下游会话 | 保留既有 Legacy 下游会话；仅当能力指纹变化时关闭 |
| 平台验收 | Windows 11 验收；Linux/macOS 跨平台抽象与构建说明 |

## Data Flow

### Flow 1：应用启动与托盘常驻

1. `main` 解析 `--config <path>` 与 `--hidden`，由 COMP-7 创建 Wails v3 应用与单实例锁；第二实例只把前台请求交给首实例并退出。
2. COMP-5 读取配置（不存在则写默认配置），执行严格校验与 `${VAR}` 展开；失败时仍启动窗口并由 UI 展示配置错误，不启动 HTTP 监听。
3. COMP-1 创建实例表与 COMP-2 监听器，绑定 `127.0.0.1:<port>`；端口占用时记录错误并通过事件通知 UI，应用保持可操作。
4. COMP-7 显示主窗口（`--hidden` 时不显示）并创建托盘图标与菜单；COMP-8 挂载后调用快照绑定获取完整状态。
5. 所有已启用服务器初始为 `stopped`（未启动、允许懒启动）；此时不拉起任何上游进程。

### Flow 2：懒启动、协议探测与上游握手

1. 下游请求经路由命中服务器名称；COMP-1 取得 `instanceRunner` 并调用 `ensureRunning(deadline)`。若实例被手动停止则立即返回 `PROXY_INSTANCE_STOPPED`；若禁用则在路由层已返回 404。
2. 若状态为 `stopped`（首次）或 `restarting`，`ensureRunning` 通过单飞通道等待唯一一次启动尝试；其余并发请求挂起在同一个完成通道上。
3. COMP-3 启动连接器：stdio 启动子进程（非 shell，合并环境，设置 `cwd`，持续读取 stdout/stderr）；HTTP 初始化上游 HTTP 客户端。
4. COMP-4 根据 `protocol` 执行上游协商：

```text
protocol = auto:
  发送 Modern server/discover 探测（stdio 直接发送带 Modern _meta 的请求；HTTP 使用
  MCP-Protocol-Version: 2026-07-28、Mcp-Method: server/discover 与对应 _meta）
  ├─ 返回有效 DiscoverResult 且包含 2026-07-28  → 锁定 Modern 2026-07-28，缓存 discover 结果
  ├─ 返回可识别的 Modern 错误且列出 2026-07-28 → 按支持列表判定是否可用 Modern
  └─ 超时（探测预算 min(3s, handshakeTimeout/3)）、非 Modern 错误或 4xx 非 Modern 错误体
       → 回退 Legacy：以 2025-11-25 发送 initialize（上游可返回其支持的其它 Legacy 版本）
protocol = 显式版本:
  Modern 2026-07-28：发送 server/discover 校验上游支持该版本，不支持则启动失败
  Legacy 版本：直接以该版本发送 initialize；以响应中的 protocolVersion 作为上游协商版本
```

5. Legacy 模式下，上游 `InitializeResult` 保存为原始 JSON 并计算能力指纹，COMP-4 随后向上游发送一次 `notifications/initialized`。Modern 模式下不存在初始化与会话，后续请求逐条携带 `_meta`。
6. 启动成功后将实例置为 `running`，记录 PID（stdio）与启动时间，广播状态事件；等待中的请求继续按各自时代处理。启动或握手在总预算内失败则置为 `restarting`、记录 `lastError` 并按退避调度下一次尝试。

**上游初始化请求参数（Legacy）：** `clientInfo = {name: "MCPProxy", version: <app version>}`；`capabilities = {roots: {listChanged: false}, sampling: {}, elicitation: {}}`；`protocolVersion` 为待协商版本。这是代理作为上游客户端的能力声明，与下游各客户端声明无关。

### Flow 3：Legacy 初始化语义缓存与下游会话建立

1. 下游 `POST /<name>/mcp` 的 JSON-RPC `initialize` 被识别为 Legacy 初始化；COMP-2 先完成 Host/Origin/体积/Content-Type/Accept 校验。
2. COMP-1 调用 `ensureRunning`，确保上游已按 Legacy 完成一次握手。若上游锁定 Modern，返回包含支持版本的 JSON-RPC 错误。
3. COMP-4 在代理支持的 Legacy 集合 `{2025-03-26, 2025-06-18, 2025-11-25}` 中协商：若下游请求版本在集合中则回应该版本，否则回应 `2025-11-25`。响应复制缓存的上游 `capabilities`、`serverInfo`、`instructions` 及其它字段，仅替换 `protocolVersion` 与 JSON-RPC `id`。
4. COMP-2 生成密码学随机的 `Mcp-Session-Id`，建立 `DownstreamSession`（协商版本、客户端信息与能力、空订阅集合、日志级别未设置、待处理映射），以 `Content-Type: application/json` 返回 `InitializeResult`，并在响应头写入 `Mcp-Session-Id`。
5. 后续下游 `notifications/initialized` 返回 HTTP 202 并丢弃；其它请求必须携带 `Mcp-Session-Id`，缺失返回 400，未知或已关闭返回 404。
6. `GET /<name>/mcp` 携带会话标识时建立独立 SSE 通知流；若该会话已有独立流则关闭旧流并以新流替换；`DELETE` 返回 204 并仅关闭该下游会话。会话不设空闲超时。

**为什么 2024-11-05 不在支持集合：** 该版本只对应已废弃的 HTTP+SSE 传输，而本项目仅实现 Streamable HTTP；因此下游与上游的 Legacy 版本范围统一为 `2025-03-26` 至 `2025-11-25`，`2024-11-05` 在配置校验阶段被拒绝。

### Flow 4：Legacy 请求转发、ID 与进度令牌重映射

1. 下游 POST 携带会话标识与单个 JSON-RPC 请求/通知/响应。COMP-2 校验 `MCP-Protocol-Version`：缺失时按会话协商版本；出现但与会话版本不一致或不受支持时返回 400。
2. 通知（如 `notifications/cancelled`）与客户端对上游主动请求的响应直接按会话映射转发或消费；其余请求经 COMP-1 确保实例运行后进入 COMP-4 转发器。
3. 转发器为每个下游请求分配全局唯一的上游 ID `U`，记录 `PendingRequest{upstreamID, sessionID, downstreamID, progressToken, kind, timer, requestStream}`。若请求 `params._meta.progressToken` 存在，代理分配唯一上游进度令牌 `P`（代理生成的字符串）并改写上游请求；否则不添加。下游原始进度令牌按原始 JSON 值与类型保存，恢复时原样还原。
4. 上游响应返回时，转发器依据 `U` 找到归属会话，恢复原始 JSON-RPC `id`，将进度令牌恢复为下游原值，经该请求的 POST SSE 响应流写出最终响应并结束该流；若响应是错误对象，原样保留 `code`、`message`、`data`。
5. 下游取消通知 `notifications/cancelled` 的 `requestId` 经映射改写为 `U` 后发往上游；若上游先返回响应则映射已清理，取消被忽略。Legacy POST 连接断开本身不视为取消，请求可继续至完成或会话关闭；会话 DELETE、会话关闭与应用退出会向仍在上游执行的请求发送取消并清理映射。
6. 进度通知 `notifications/progress` 按 `progressToken = P` 查找归属请求，恢复下游令牌后仅发送到归属会话；优先写入该请求仍存活的 POST SSE 流，否则写入该会话的独立 GET SSE 流；两者都不存在时丢弃并记录调试日志。
7. 下游请求的 POST 响应统一使用 `Content-Type: text/event-stream`：上游产生的相关进度/服务端请求/通知与最终响应按顺序作为 SSE 事件写出，最终响应后关闭该 POST 流。纯通知/响应 POST 返回 202。

### Flow 5：Legacy 通知、订阅与日志级别路由

- **请求相关通知**（如 `notifications/progress`）：按 Flow 4 的进度令牌映射定向到唯一所属会话。
- **资源订阅与更新**：COMP-4 拦截 Legacy 下游 `resources/subscribe` 与 `resources/unsubscribe` 请求，不逐条透传。会话首次订阅某 URI（引用计数 0→1）时，代理以内部请求 ID 向上游发送订阅并把上游结果返回给该下游请求；已有其他订阅者（≥1）时仅在本地增加引用计数并返回成功 `{}`。取消订阅时若非最后一个订阅者则仅在本地减少计数并返回成功；由 1→0 时向上游发送退订并把结果返回给触发方。会话关闭导致计数归零时异步向上游发送退订并记录失败日志。若上游未声明对应能力，内部请求会得到错误并返回给触发方。`notifications/resources/updated` 仅发送给 `Subscriptions` 包含该 URI 的下游会话。
- **日志级别与日志消息**：COMP-4 拦截 Legacy 下游 `logging/setLevel` 请求，若上游未声明 `logging` 能力则直接返回方法不可用错误；否则记录每会话阈值并计算活动会话中最宽松（最详细）的阈值；仅当聚合阈值变化时向同一上游发送一次内部 `logging/setLevel` 请求，若上游成功则更新本地聚合状态并向下游返回成功，若失败则不更新并返回上游错误；聚合阈值未变化时直接返回本地成功。收到 `notifications/message` 后按各会话阈值过滤（未设置阈值的会话按上游默认接收全部已发出日志）。会话关闭时重新计算聚合阈值，必要时异步同步上游并记录失败。
- **列表变更通知**（`notifications/tools/list_changed`、`notifications/resources/list_changed`、`notifications/prompts/list_changed`）：广播给全部活动 Legacy 会话（写入其独立 GET SSE 流；若某会话没有独立流则丢弃该会话的副本并记录调试日志）。
- **未识别通知**：广播给全部活动 Legacy 会话；请求相关的 `id` 响应绝不广播。
- **上游会话恢复后**：若能力指纹未变而保留了下游会话，代理在重新握手后重放由下游状态推导出的上游订阅集合与聚合日志级别，恢复共享上游的订阅状态。

### Flow 6：Legacy 上游主动请求（唯一在飞策略）

1. 上游向客户端发出 `sampling/createMessage`、`roots/list` 或 `elicitation/create`（携带上游请求 ID）。
2. COMP-4 检查该上游实例的全局在飞表：若在飞下游请求数恰好为 1，且该请求所属会话在 `initialize` 中声明了对应客户端能力（`sampling`、`roots`、`elicitation`）并且该会话仍存活，则进入转发；否则立即向上游返回 JSON-RPC 错误（如 `-32601` 或代理错误对象，`message` 说明没有唯一可用客户端），不排队、不打断任何下游请求。
3. 转发时，代理为该会话分配新的下游请求 ID `C`，通过唯一在飞请求的 POST SSE 流（若仍开启）或该会话的独立 GET SSE 流发送请求并登记 `serverRequestPending{C, upstreamID, sessionID, timer}`。
4. 下游以 POST 发送的 JSON-RPC 响应（HTTP 202 接受）按 `C` 找到记录，恢复上游请求 ID 后发往上游；下游返回错误时透传错误对象；客户端断开或超时（若配置了请求超时）时向上游返回错误并清理记录。
5. Legacy 下游发送的 `notifications/roots/list_changed` 直接丢弃并记录调试日志。Modern 2026-07-28 中不存在独立的上游主动请求，MRTR 的 `resultType` 与 `inputRequests`/`inputResponses` 作为普通消息随响应流透传，不受本流程限制。

### Flow 7：Modern 2026-07-28 直通

1. 请求体 `params._meta["io.modelcontextprotocol/protocolVersion"]` 存在，或 `MCP-Protocol-Version` 头为 `2026-07-28`（或更高 Modern 版本）时，归类为 Modern 请求。
2. COMP-2 执行 Modern 校验：必须为 `POST`；`Content-Type: application/json`；对 JSON-RPC 请求，`MCP-Protocol-Version` 必须存在且等于 `_meta` 中的协议版本；必须包含 `Mcp-Method` 且与请求 `method` 一致；`tools/call`、`resources/read`、`prompts/get` 必须包含 `Mcp-Name` 并与 `params.name` 或 `params.uri` 一致（支持规范规定的 Base64 哨兵解码比较）。`Mcp-Param-*` 等其它 `Mcp-*` 头透传。请求的头部缺失或不匹配按 2026-07-28 规范返回 HTTP 400 与对应 JSON-RPC 错误；通知按表中的宽松规则处理；协议版本取值在步骤 4 校验。
3. 下游 `GET`/`DELETE` 返回 405（`Allow: POST`）。Modern 客户端不能在 POST 中发送 JSON-RPC 响应（返回 400）。
4. 版本校验：若请求版本不是 `2026-07-28`（例如未知的更高版本），返回 HTTP 400 与 `UnsupportedProtocolVersionError`（-32022），`data.supported` 为 `["2026-07-28"]`。随后 COMP-1 确保上游实例运行且锁定 Modern；若上游为 Legacy，返回 HTTP 400 纯文本错误（说明该服务器锁定 Legacy 及兼容边界），且绝不返回可识别的 Modern JSON-RPC 错误体，使双时代客户端按 2026-07-28 规范回退到 Legacy initialize；仅支持 Modern 的客户端会向用户显示该错误。
5. 请求经全局上游 ID 重映射（共享 stdio 时必需；HTTP 上游同样统一走映射表）后转发给上游：Modern 上游 HTTP 请求由 COMP-3 构造上游头（`MCP-Protocol-Version`、`Mcp-Method`、`Mcp-Name`、`Mcp-Param-*`、`Content-Type`、`Accept` 与配置头），Modern stdio 上游直接写换行 JSON。请求响应若为 SSE 则逐事件透传，若为 JSON 则原样返回 JSON；`subscriptions/listen` 长流保持打开直到客户端关闭或上游结束。通知转发上游后上游接受则返回 202（无响应体），拒绝则返回对应错误。
6. 下游关闭响应流时，COMP-2 取消该请求上下文，COMP-3/COMP-4 中止对应上游请求（关闭上游 HTTP 响应体并取消请求上下文，或向 stdio 上游发送适用的取消/清理状态），并从映射表移除记录。
7. `server/discover` 在启动探测时已调用并缓存结果；下游的 `server/discover` 作为普通请求转发给上游（若实例已运行），结果透传并在成功后刷新缓存。

### Flow 8：崩溃、HTTP 会话丢失与能力指纹

1. **stdio 异常退出 / stdout 协议错误**：读协程发现退出或解析失败，COMP-3 将状态置为 `restarting`，记录 `lastError` 与退出码；COMP-1 让该实例全部在飞请求以 `PROXY_UPSTREAM_UNAVAILABLE` 或 `PROXY_UPSTREAM_PROTOCOL_ERROR` 结束，不重试。
2. **Legacy HTTP 上游会话丢失（404）**：COMP-3 使触发 404 的那条在飞请求以 `PROXY_UPSTREAM_SESSION_LOST` 失败，不重试；标记上游会话丢失，关闭旧上游流并重新探测/初始化。
3. 重启/重建按退避调度：首次延迟 1s，每次乘以倍率 2 直到 30s；成功启动并稳定运行 60s 后重置。手动启动、重启或配置修改会重置退避并立即尝试。
4. 重建完成并取得新的 Legacy `InitializeResult` 后，COMP-4 计算新能力指纹（对规范化后的 `protocolVersion`、`capabilities`、`serverInfo`、`instructions` 及缓存中其它握手字段做 SHA-256）：
   - 指纹相同：保留全部既有下游 Legacy 会话（包括其订阅、日志级别与能力）并重放上游订阅与日志级别；后续请求继续可用。
   - 指纹不同或上游时代/版本发生变化：关闭全部既有下游 Legacy 会话与 SSE 流（其后的请求返回 404），新会话使用新缓存。
5. Modern 上游没有下游会话，不需要关闭动作；重启后重新探测并锁定时代；若协议时代/版本变化，后续 Legacy 请求会被拒绝或按新锁定状态处理。

### Flow 9：配置保存与热应用

1. COMP-7 绑定 `SaveConfig` 接收候选配置（未展开的 `${VAR}` 模板）；COMP-5 执行全量校验、环境变量展开校验、保留头校验、端口范围校验与名称校验；失败时返回字段错误，旧状态不变且不写文件。
2. 若 `listen.port` 变化：COMP-2 尝试预先绑定新端口（暂不开始对外服务）；失败则返回错误；成功则继续。
3. COMP-5 将新配置写入同目录临时文件、同步并原子替换目标文件；若写失败，关闭新监听器并返回错误，旧配置与旧监听保持不变。
4. 写入成功后 COMP-1 应用差异：
   - 端口变化：切换到新监听器并关闭旧监听器；关闭全部下游会话与连接；保持上游实例运行。
   - 新增或 `disabled: true → false`：创建未启动实例（懒启动）；若之前禁用了同名服务器则使用新配置。
   - 运行中且影响行为的字段变化（transport、protocol、command、args、env、cwd、url、headers、超时、退避）：停止旧实例并按新配置立即重启。
   - 未运行且被修改：更新配置，保持未启动。
   - 删除或 `disabled: false → true`：停止实例（含子进程树/上游流）并移出路由；其既有下游会话失效。
5. COMP-1 广播配置已应用事件与实例状态事件，UI 刷新快照。外部直接编辑配置文件不被监听；运行时以最近一次启动或 UI 保存结果为准。

### Flow 10：UI 监控、日志与审计事件

1. COMP-6 每 2 秒轮询运行中 stdio 实例的 PID，通过 gopsutil 采集 CPU 百分比与内存；HTTP 上游相关字段为 `null`。同时从实例注册表读取状态、会话数、在飞数、累计请求/错误与最近错误，形成 `MetricsSnapshot`。
2. 日志写入时（上游 stderr 行或代理事件）经字段入口做截断与脱敏后进入该实例的 200 条环形缓冲；审计在请求完成、失败或被拒绝时写入，生成方法、耗时、结果状态、错误码与脱敏参数摘要。
3. COMP-6 将日志与审计记录放入批量队列，以不超过 200ms 的间隔合并为 `logs:append` 与 `audit:append` 事件；实例状态变化立即发送 `instance:state`；指标以 `metrics:tick` 发送。
4. Web UI 挂载或窗口重新显示时调用 `GetSnapshot` 获取完整配置、监听状态、实例快照、日志与审计缓冲；运行期间消费 Wails 事件更新本地响应式状态。
5. 用户清除日志/审计或切换审计开关时调用绑定方法，COMP-6 修改缓冲或开关并发送状态事件；清除不影响运行中的实例与上游进程。

### Flow 11：退出关闭

1. 用户从托盘选择退出；COMP-7 调用 COMP-1 `Shutdown(ctx)`。
2. COMP-2 停止接受新连接并关闭监听与所有下游会话；为 Legacy 会话的在飞请求向仍存活的上游发送取消（尽力而为）。
3. COMP-3 并行停止全部上游实例：Legacy HTTP 上游尽力发送 `DELETE`（携带会话标识）并关闭响应流；stdio 子进程先关闭 stdin，等待最多 5 秒，再终止进程树并等待最多 2 秒，最后强制结束。
4. COMP-6 停止采样并释放事件发送；Wails 应用退出。单实例锁随进程退出释放，再次启动可正常绑定端口。

## Integration Points

### Internal Integration Points

| Source | Target | Protocol | Data Format | Purpose |
|---|---|---|---|---|
| COMP-8 Web UI | COMP-7 Desktop Shell | Wails v3 bindings | JSON 序列化的 Go 参数/返回值 | 查询快照、保存配置、启停实例、清除日志/审计、设置审计与自启 |
| COMP-7 Desktop Shell | COMP-8 Web UI | Wails v3 events | JSON 序列化事件负载 | 状态、指标、日志/审计增量与配置应用通知 |
| COMP-7 Desktop Shell | COMP-1 Core Engine | Go 接口 | 内存结构 | 启动、热应用、启停、快照、退出 |
| COMP-2 HTTP Proxy Handler | COMP-1 Core Engine | Go 接口 | `jsonrpc.Message`、会话与路由请求 | 路由与转发、会话与流生命周期 |
| COMP-1 Core Engine | COMP-3 Upstream Manager | Go 接口 | `InstanceCommand`、运行状态与事件 | 懒启动、手动启停、实例差异应用 |
| COMP-1/2/3 | COMP-4 Protocol Engine | Go 接口 | JSON-RPC 消息、协议元数据、映射表 | 版本识别、协商、ID/令牌重映射、过滤与指纹 |
| COMP-1/2/3 | COMP-5 Config Manager | Go 接口 | `Config`、`ValidationError`、差异集 | 校验、展开、保存、热应用 |
| COMP-1/2/3 | COMP-6 Telemetry Service | Go 接口 | 指标点、日志/审计条目、事件 | 观测与 UI 推送 |

### External Integration Points

#### 下游 MCP 客户端（Streamable HTTP）

- 端点：`http://127.0.0.1:<port>/<mcpname>/mcp`。
- Legacy：`POST`（请求/通知/客户端响应）、`GET`（独立 SSE）、`DELETE`（终止下游会话）；要求 `Mcp-Session-Id` 与 `MCP-Protocol-Version` 规则符合 2025-era Streamable HTTP。
- Modern：仅 `POST`；要求 `MCP-Protocol-Version: 2026-07-28`、`Mcp-Method`、`Mcp-Name`（条件必需）与 `_meta` 一致；响应可为 JSON 或 SSE；取消由关闭流触发。
- 错误处理：传输级校验使用 HTTP 状态码；会话内业务与上游错误以 JSON-RPC 错误响应对象返回。完整契约见 Interface Contracts。

#### 上游 stdio MCP 服务器

- 启动：`exec.Command` 直接启动，无 shell；环境变量为父进程环境 + 配置 `env`；工作目录为配置 `cwd`（如有）。
- 帧格式：stdin/stdout 上每行一条 JSON-RPC 消息（LF 分隔，消息内不得含未转义换行）；stderr 按行采集为日志，不参与协议。
- 生命周期：由 COMP-3 唯一管理；退出后按退避重启；停止时关闭 stdin 后按进程树终止。

#### 上游 Streamable HTTP MCP 服务器

- 配置：`url` 与 `headers`；`headers` 中禁止覆盖协议头。
- Legacy：一次 `initialize` + `initialized`；保存 `Mcp-Session-Id`（如有）；后续请求带 `MCP-Protocol-Version` 与 `Mcp-Session-Id`；GET SSE 在支持时建立并在断开后（会话仍有效时）按 1s 间隔重连，不支持可恢复事件（不发送 `Last-Event-ID`）；停止时尽力 DELETE。
- Modern：逐请求 POST；转发标准头与 `_meta`；响应 SSE/JSON 透传；`subscriptions/listen` 长流直连并随下游断开而关闭。

#### Wails 与操作系统

- Wails v3 单实例锁、系统托盘、窗口事件、Autostart 管理器、事件总线与绑定生成。
- 平台适配：Windows 11 x64（验收）、Linux、macOS 的配置目录、进程树终止与构建说明；不调用浏览器外部接口，不暴露管理 HTTP 端口。

## Interface Contracts

### Configuration Schema

配置文件为 UTF-8 JSON，顶层只允许 `listen`、`defaults`、`servers`。配置保存时保留模板原文（不写展开值）。

```json
{
  "listen": { "port": 8765 },
  "defaults": {
    "startTimeoutMs": 30000,
    "handshakeTimeoutMs": 30000,
    "requestTimeoutMs": 0,
    "restart": {
      "initialDelayMs": 1000,
      "multiplier": 2,
      "maxDelayMs": 30000,
      "stableResetMs": 60000
    }
  },
  "servers": {
    "filesystem": {
      "transport": "stdio",
      "protocol": "auto",
      "command": "npx",
      "args": ["-y", "@modelcontextprotocol/server-filesystem", "E:\\data"],
      "env": { "API_TOKEN": "${FILESYSTEM_TOKEN}" },
      "cwd": "E:\\work",
      "disabled": false,
      "requestTimeoutMs": 0
    },
    "remote-tools": {
      "transport": "http",
      "protocol": "auto",
      "url": "https://mcp.example.com/mcp",
      "headers": { "Authorization": "Bearer ${REMOTE_MCP_TOKEN}" },
      "disabled": false,
      "startTimeoutMs": 30000,
      "handshakeTimeoutMs": 30000,
      "requestTimeoutMs": 0
    }
  }
}
```

| 字段 | 类型 | 必填 | 默认值 | 约束与语义 |
|---|---|---|---|---|
| `listen.port` | integer | 否 | 8765 | 1–65535；监听地址固定 `127.0.0.1`，无 host 字段 |
| `defaults.startTimeoutMs` | integer | 否 | 30000 | 大于 0；启动连接器/子进程预算 |
| `defaults.handshakeTimeoutMs` | integer | 否 | 30000 | 大于 0；探测、初始化、discover 总预算 |
| `defaults.requestTimeoutMs` | integer | 否 | 0 | 0 表示不限制；大于 0 时限制单个转发中的下游请求 |
| `defaults.restart.initialDelayMs` | integer | 否 | 1000 | 大于 0；首次崩溃重启延迟 |
| `defaults.restart.multiplier` | number | 否 | 2 | ≥1；每次失败后的倍率 |
| `defaults.restart.maxDelayMs` | integer | 否 | 30000 | ≥ initialDelayMs；退避上限 |
| `defaults.restart.stableResetMs` | integer | 否 | 60000 | 稳定运行达到该时长后重置退避计数 |
| `servers.<name>` | object | 否 | 空映射 | 键为服务器名称，匹配 `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$` |
| `transport` | string | 是 | — | `stdio` 或 `http` |
| `protocol` | string | 否 | `auto` | `auto`、`2026-07-28`、`2025-11-25`、`2025-06-18`、`2025-03-26`；`2024-11-05` 被拒绝 |
| `disabled` | boolean | 否 | false | true 时不启动、不暴露路由，既有实例与会话停止 |
| `command` | string | stdio 必填 | — | 可执行文件或命令名；不通过 shell 解释 |
| `args` | string array | 否 | 空数组 | 逐项作为参数传递，不拆分或通配展开 |
| `env` | object(string→string) | 否 | 空对象 | 与父进程环境合并，同名覆盖；值支持 `${VAR}` |
| `cwd` | string | 否 | 空 | 子进程工作目录；必须存在且为目录 |
| `url` | string | http 必填 | — | 仅 `http` 或 `https`；允许路径与查询；支持 `${VAR}` |
| `headers` | object(string→string) | 否 | 空对象 | 附加到上游请求；键不得为保留头；值支持 `${VAR}` |
| `startTimeoutMs` 等 | integer | 否 | 继承 `defaults` | 每服务器覆盖；语义同默认值；`requestTimeoutMs: 0` 显式表示不限制 |
| `restart` | object | 否 | 继承 `defaults` | 每服务器覆盖重启退避参数，字段同默认值 |

**校验与展开规则：**

- 严格模式：未知字段、类型不符、跨传输字段（如 stdio 配 `url`、http 配 `command`）、保留头、非法名称、越界端口与非法 URL 均返回带 JSON 路径的错误。
- 保留请求头（不区分大小写）：`host`、`content-type`、`accept`、`content-length`、`transfer-encoding`、`connection`、`mcp-protocol-version`、`mcp-session-id` 及任何 `mcp-` 前缀头。
- `${VAR}` 语法：`${` 后接 `[A-Za-z_][A-Za-z0-9_]*` 再接 `}`；仅支持整段或嵌入字符串替换，不支持默认值/转义；缺失变量在加载与保存前校验时报错，错误只包含字段路径与变量名。
- 展开范围：`command`、`args` 各元素、`cwd`、`env` 各值、`url`、`headers` 各值；不展开服务器名称与对象键。
- 每服务器覆盖字段使用指针/存在性语义区分“未设置”与“显式 0”，仅在 `requestTimeoutMs` 允许 0。

### Downstream HTTP Endpoint Contract

**基础规则：**

| 项目 | 契约 |
|---|---|
| 绑定 | `127.0.0.1:<listen.port>`，不可配置为其他地址 |
| 路径 | `/<mcpname>/mcp`；`mcpname` 区分大小写；未知/非法/禁用名称返回 404 |
| 方法 | Legacy：POST、GET、DELETE；Modern：仅 POST；其他方法 405 且带 `Allow` |
| Host | 允许 `127.0.0.1:<port>`、`localhost:<port>`；否则 403 |
| Origin | 缺失则允许；存在时仅允许 `http://127.0.0.1:<port>`、`http://localhost:<port>`；否则 403；不返回 CORS 头 |
| 请求体 | 单条 JSON-RPC 消息；上限 4 MiB，超出 413；批量数组返回 400（JSON-RPC `-32600`） |
| Content-Type | POST 必须为 `application/json`，否则 415 |
| Accept | Legacy POST 按规范要求客户端支持 `application/json` 与 `text/event-stream`；Modern 按 2026-07-28 规范；代理响应可选择 JSON 或 SSE |
| 超时 | 无全局请求超时；`requestTimeoutMs > 0` 时从请求交给上游开始计时，到期取消上游请求并返回 `PROXY_REQUEST_TIMEOUT`；懒启动/重启等待另由启动与握手超时约束；Legacy GET SSE 与 Modern `subscriptions/listen` 长连接不受请求超时限制，由下游关闭或会话关闭终止 |
| 管理面 | 无 HTTP 管理接口；其他路径 404 |

**Legacy 2025-era 接口语义：**

| 请求 | 行为 |
|---|---|
| `POST` + `initialize` | 触发/复用上游握手；`Content-Type: application/json` 返回改写后的 `InitializeResult`；响应头 `Mcp-Session-Id: <随机可见 ASCII>` |
| `POST` + `notifications/initialized` | 要求有效会话；返回 202 并吞掉通知 |
| `POST` + 请求/通知/客户端响应 | 要求 `Mcp-Session-Id` 与会话存在；缺失返回 400、未知/关闭返回 404；`MCP-Protocol-Version` 缺失用会话版本，出现但不等于会话版本返回 400；通知/客户端响应返回 202；服务端请求返回 SSE 流（含相关通知/上游主动请求与最终响应） |
| `GET` | 要求有效会话与 `Accept` 含 `text/event-stream`；建立该会话独立 SSE 通知流（新流替换旧流）；缺失会话 400，未知 404 |
| `DELETE` | 要求有效会话；关闭该下游会话与所有流，向其未完成请求发送取消，返回 204；不影响上游实例与其他会话 |
| 其他方法 | 405 |

**Modern 2026-07-28 接口语义：**

| 请求 | 行为 |
|---|---|
| `POST` 请求 | 校验 `MCP-Protocol-Version` 与 `_meta` 中的协议版本一致；校验 `Mcp-Method`、按需 `Mcp-Name`（含 Base64 哨兵解码比较）：缺失或不匹配按规范返回 400 + JSON-RPC 错误；HTTP 上游若返回 JSON 则透传 JSON，SSE 则逐事件透传；stdio 上游默认以 SSE 返回（可携带请求相关通知）并在最终响应后结束 |
| `POST` 通知 | 经时代分类为 Modern 的通知：若携带 `MCP-Protocol-Version`/`_meta.protocolVersion` 则校验二者一致且为 `2026-07-28`；若提供 `Mcp-Method` 则校验与 `method` 一致（2026-07-28 规范未定义通知的必需头，未提供时不强制）；转发上游，上游接受返回 202（无响应体），拒绝时按对应 HTTP/JSON-RPC 错误返回；不建立长连接 |
| `POST` 响应 | Modern 客户端不得发送 JSON-RPC 响应；返回 400 |
| `GET` / `DELETE` | 405，`Allow: POST` |
| `subscriptions/listen` | 作为普通 POST 请求转发，SSE 响应保持打开直到完成/关闭；下游断开取消上游请求 |
| 请求版本不受支持（声明的 Modern 版本不是 `2026-07-28`） | HTTP 400 + JSON-RPC `-32022`，`data: {supported: ["2026-07-28"], requested: "<请求版本>"}` |
| 上游锁定 Legacy | HTTP 400 纯文本错误（非可识别 Modern JSON-RPC 错误体），允许双时代客户端按规范回退到 Legacy `initialize`；不使用 `-32022` |

**代理错误对象格式：**

```json
{
  "jsonrpc": "2.0",
  "id": 17,
  "error": {
    "code": -32051,
    "message": "upstream instance is unavailable",
    "data": {
      "proxyCode": "UPSTREAM_UNAVAILABLE",
      "server": "filesystem"
    }
  }
}
```

- 若请求尚未解析出 `id`，`id` 为 `null`。
- 当 `proxyCode` 为 `PROTOCOL_MISMATCH` 时，`data.supported` 列出当前可用的协议版本，必要时包含 `data.requested`。
- 传输级错误（403/404/405/413/415/400 协议校验）可返回纯文本或 JSON 错误体；已进入 MCP 请求处理的错误统一返回 JSON-RPC 错误对象。
- 上游错误响应原样透传，不重新编号、不改写 `error.data`。

### Upstream Connection Contract

**stdio：**

- 帧格式：每条 JSON-RPC 消息编码为单行 UTF-8 JSON 加 LF；写入由单一 writer 协程串行化；读取协程按行解析，单行上限 16 MiB（超出视为协议错误）。
- stdout 非 JSON 行：记录错误日志（截断/脱敏）、使在飞请求失败、按崩溃处理并重启。
- stderr：按行采集为日志，单行截断至 2048 字节；不阻塞读取。
- 初始化：代理发送一次 `initialize`（固定 `clientInfo` 与客户端能力）与一次 `notifications/initialized`；Modern 下发送 `server/discover` 并以带 `_meta` 的逐请求消息通信。

**Streamable HTTP 上游：**

- 自定义头：配置 `headers` 附加到每次请求；保留头在配置校验阶段被拒绝。
- Legacy：`initialize` POST 保存响应头 `Mcp-Session-Id` 与响应中的 `protocolVersion`；后续 POST 携带 `Mcp-Session-Id`（如有）与 `MCP-Protocol-Version: <上游协商版本>`；尝试建立 GET SSE 流（405 可接受，代表不提供独立流）；会话丢失（404）按 Flow 8 处理；停止时如果存在会话 ID 则发送 DELETE。
- Modern：每次 POST 使用 `Content-Type: application/json`、`Accept: application/json, text/event-stream`、`MCP-Protocol-Version: 2026-07-28`、`Mcp-Method`、按需 `Mcp-Name`、其它 `Mcp-Param-*`；透传 `_meta` 与流式响应。
- URL 与请求体限制：上游响应体在流式转发时不做整包缓冲；非流式 JSON 响应单条受 4 MiB 下游限制之外的实现安全上限（默认 16 MiB）保护，超出按上游协议错误处理。

**Legacy 初始化响应改写契约：**

- 输入：上游缓存原始 `InitializeResult` JSON 与下游 `initialize` 请求的 `params.protocolVersion`。
- 输出：与下游请求同 `id` 的 JSON-RPC 响应；`result.protocolVersion` = 下游请求版本若属于 `{2025-03-26, 2025-06-18, 2025-11-25}`，否则 `2025-11-25`；`result.capabilities`、`result.serverInfo`、`result.instructions` 及其它字段保持缓存值；不修改上游缓存本身。

**协议探测预算：** `auto` 探测的 `server/discover` 等待时间取 `min(3000ms, handshakeTimeoutMs / 3)`；回退 Legacy 后剩余的握手时间仍受总 `handshakeTimeoutMs` 约束。显式 `protocol` 跳过 Modern 探测，直接按锁定版本校验或初始化。

### Wails Bridge Contract

仅列出 Web UI 与桌面外壳之间的对外契约；内部实现细节不通过该桥接泄漏。

**绑定方法（由 COMP-7 暴露，COMP-8 调用）：**

| 方法 | 入参 | 返回 | 语义 |
|---|---|---|---|
| `GetSnapshot` | 无 | `AppSnapshot` | 获取配置模板、监听状态、实例快照、设置、日志与审计缓冲 |
| `SaveConfig` | `Config` JSON 结构 | `SaveConfigResult{ok, errors[], applied, config?}` | 校验、原子保存并按 REQ-3 热应用 |
| `StartServer` | `name` | `error` | 手动启动被停止的服务器 |
| `StopServer` | `name` | `error` | 手动停止并阻止懒启动 |
| `RestartServer` | `name` | `error` | 手动重启（重置退避） |
| `ClearLogs` | `serverName`（可为空表示全部） | `error` | 清空内存日志缓冲 |
| `ClearAudit` | `serverName`（可为空表示全部） | `error` | 清空内存审计缓冲 |
| `SetAuditEnabled` | `enabled` | `error` | 全局开关请求审计 |
| `GetAutostart` / `SetAutostart` | 无 / `enabled` | `bool` / `error` | 查询或切换开机自启并同步托盘菜单 |

**事件（COMP-7 发送，COMP-8 订阅）：**

| 事件 | 负载 | 触发 |
|---|---|---|
| `instance:state` | `InstanceSnapshot` | 实例状态、协议、PID、最近错误变化 |
| `metrics:tick` | `[]InstanceSnapshot` | 约每 2 秒的指标与计数快照 |
| `logs:append` | `{server: string, entries: LogEntry[]}` | 批量日志增量（≤200ms 合并） |
| `audit:append` | `{server: string, entries: AuditEntry[]}` | 批量审计增量（≤200ms 合并） |
| `config:applied` | `{listenPort, serverNames[]}` | 配置保存并热应用完成 |
| `app:error` | `{message: string, code?: string}` | 监听失败、配置加载失败等应用级错误 |

**Wails 绑定不返回的内容：** 不返回 `${VAR}` 展开后的密钥值；敏感配置项只返回原始模板并默认掩码显示；日志与审计事件只包含已脱敏/截断的条目。

### Proxy Error Codes

| JSON-RPC 错误码 | `data.proxyCode` | 含义 | 典型场景 |
|---|---|---|---|
| -32050 | `PROTOCOL_MISMATCH` | 下游与上游无共同协议时代/版本 | Legacy 客户端访问 Modern 上游、Modern 请求版本不支持 |
| -32051 | `UPSTREAM_UNAVAILABLE` | 上游不可用或已退出 | 启动失败、崩溃、健康等待超时 |
| -32052 | `UPSTREAM_HANDSHAKE_FAILED` | 启动或握手失败/超时 | `initialize`/`server/discover` 失败、握手超时 |
| -32053 | `NO_UNIQUE_CLIENT` | 无唯一在飞客户端可承接上游主动请求 | 上游主动请求到达时 0 个或多个在飞请求，或客户端无对应能力 |
| -32054 | `REQUEST_TIMEOUT` | 转发请求超过每服务器请求超时 | `requestTimeoutMs > 0` 触发 |
| -32055 | `UPSTREAM_SESSION_LOST` | Legacy HTTP 上游会话丢失（404） | 触发 404 的在飞请求失败 |
| -32056 | `INSTANCE_STOPPED` | 实例被手动停止 | 手动停止后新的下游请求 |
| -32057 | `UPSTREAM_PROTOCOL_ERROR` | 上游协议错误 | stdout 非法 JSON、异常响应帧 |

说明：`-32022` 为 MCP 2026-07-28 定义的 `UnsupportedProtocolVersionError`，由规范沿用；`-32050` 至 `-32057` 为代理实现定义的服务端错误范围，均携带 `data.proxyCode` 字符串供客户端与 UI 稳定识别。上游返回的业务错误不转换。

## Components

### COMP-1 Core Engine

- **职责：** 组合根；持有 `ConfigManager`、`UpstreamManager`、`TelemetryService` 与实例注册表；实现 `ProxyEngine` 外部接口、配置热应用编排、快照读取与退出流程。
- **边界：** 不解析 HTTP、不直接读写子进程管道、不包含 Wails 类型；只通过组件接口协调。
- **关键接口：**

```go
type ProxyEngine interface {
    Start(ctx context.Context) error
    ApplyConfig(ctx context.Context, next Config) error
    Snapshot() AppSnapshot
    StartInstance(ctx context.Context, name string) error
    StopInstance(ctx context.Context, name string) error
    RestartInstance(ctx context.Context, name string) error
    Shutdown(ctx context.Context) error
}
```

- **并发：** 注册表使用 `sync.RWMutex`；配置应用串行执行（单写锁），实例启停命令排队到 Upstream Manager；热应用前完成新监听器预绑定，避免半应用状态。

### COMP-2 HTTP Proxy Handler

- **职责：** 持有 `http.Server` 与监听器生命周期；维护 `http.Server` 路由；执行本机安全校验；识别协议时代；维护 Legacy 下游会话表与 SSE 流；把转发请求交给 COMP-1/COMP-4；处理 Modern 验证与流式透传。
- **边界：** 不管理上游进程或重试；不在处理器内做协议版本协商决策（由 COMP-4 提供）；不提供静态页面或管理 API。
- **关键类型：** `SessionStore`、`DownstreamSession`、`SSEStream`、`EraClassifier`、`StreamableHTTPHandler`。
- **并发：** 每个 HTTP 请求独立 goroutine；会话表锁只保护查找/增删，SSE 写入由每流写锁或单写协程串行化；关闭流时先标记关闭再关闭 channel，防止向已关闭连接写入。

### COMP-3 Upstream Manager

- **职责：** 每个服务器一个 `instanceRunner`；状态机 `disabled | stopped | starting | running | restarting | stopping`；单飞启动；退避计时器；stdio 子进程与 HTTP 上游连接器；手动启停；能力指纹触发下游会话关闭；崩溃/会话丢失事件发布。
- **边界：** 不解析 MCP 方法语义；只把协议交互委托给 COMP-4；不持有 Wails 对象；HTTP 上游不创建本地 PID 指标。
- **关键类型：** `InstanceRunner`、`Supervisor`、`UpstreamConnector`（stdio/http 实现）、`RestartPolicy`、`HealthState`。
- **并发：** 每实例互斥保护状态与单飞通道；启动/重启在独立 goroutine 中执行，状态变化通过事件通道送达 COMP-1/COMP-6；锁不跨 `Run`/`Wait`/HTTP IO。

### COMP-4 Protocol Engine

- **职责：** 协议版本常量与支持集合；时代分类与探测/协商；Legacy 初始化缓存与响应改写；JSON-RPC 编解码与换行分帧；上游 ID/进度令牌分配与恢复；订阅引用计数与日志级别聚合；上游主动请求唯一在飞判定与转发记录；能力指纹计算；Modern 请求头校验与 Base64 哨兵解码；错误码映射。
- **边界：** 不进行网络绑定与进程创建；不直接写 Wails 事件；不持久化任何缓存（仅内存）；不实现跨时代翻译。
- **关键类型：** `ProtocolVersion`、`Era`、`PendingTable`、`InitCache`、`Fingerprint`、`SubscriptionIndex`、`LogLevelIndex`、`ServerRequestPolicy`、`HeaderValidator`。
- **并发：** `PendingTable` 使用互斥 + 原子递增 ID；进度令牌映射与请求映射在同一临界区更新；通知路由在锁外投递；唯一在飞判定在投递瞬间原子读取在飞计数。

### COMP-5 Config Manager

- **职责：** 定位默认配置目录与 `--config` 路径；加载与严格解析；默认值合并；`${VAR}` 展开与字段路径错误；保留头与名称/端口/URL 校验；配置模板原子保存；差异计算；监听端口预检协作。
- **边界：** 不做热文件监听；不写日志中的密钥；不启动或停止实例；不直接绑定端口（由 COMP-2 执行）。
- **关键类型：** `Config`、`ServerConfig`、`DefaultsConfig`、`RestartConfig`、`ValidationError`、`ConfigDiff`。
- **并发：** 加载/保存/校验使用配置级互斥；展开结果只保存在内存快照中；保存先写临时文件并同步再原子替换。

### COMP-6 Telemetry Service

- **职责：** gopsutil 周期采样（仅 stdio PID）；实例计数与延迟统计；日志/审计环形缓冲；脱敏、截断与参数摘要器；批量事件队列与节流；清除与审计开关；向 COMP-7 提供事件订阅出口。
- **边界：** 不落盘；不做历史图表与持久化；不记录展开后的密钥；不采集 HTTP 上游的本地 CPU/内存；不阻塞协议路径（写入采用非阻塞或有界队列，溢出策略为丢弃最旧并计数）。
- **关键类型：** `RingBuffer[T]`、`LogEntry`、`AuditEntry`、`MetricsSampler`、`Redactor`、`EventBatch`。
- **并发：** 每实例缓冲由独立锁保护；采样在独立 goroutine 中按 2s ticker 执行；事件批处理在独立 goroutine 中按 200ms 或批量阈值触发；读取快照时复制切片以避免锁外数据竞争。

### COMP-7 Desktop Shell Service

- **职责：** Wails v3 应用初始化；主窗口与隐藏启动；系统托盘与菜单；单实例锁与二次启动唤起窗口；Autostart 集成（注册参数为 `--hidden`，若启动时显式使用 `--config <path>` 则一并保留）；`--config`/`--hidden` 解析；把 Wails 绑定调用映射到 COMP-1/COMP-5/COMP-6，并把事件转发给 Web UI；退出时调用 `Shutdown`。
- **边界：** 不包含代理协议、配置校验或指标计算逻辑；不直接操作上游子进程（只经 COMP-1/COMP-3）；不暴露 HTTP 管理端口。
- **关键类型：** `App`、`TrayController`、`AppService` 绑定结构、`EventBridge`。
- **并发：** Wails 事件从任意 goroutine 通过应用事件通道发送；退出流程只执行一次（`sync.Once`），期间拒绝新的实例启动请求；托盘回调只投递命令，不阻塞 UI 线程。

### COMP-8 Web UI Component

- **职责：** Vue 3 + TypeScript + Naive UI 单页管理面板；维护响应式快照与事件增量；渲染概览、服务器详情、配置表单、日志/审计、设置视图；处理错误提示、掩码、未保存确认、URL 复制。
- **边界：** 不直接访问网络或文件系统，只经 Wails 生成绑定调用 Go；不引入 Pinia、Vue Router、ECharts 等未批准依赖；使用组合式函数与本地组件状态管理视图切换；不展示历史图表或持久化数据。
- **关键模块：** `bindings` 适配层、`useSnapshot`、`useEventStream`、`ServerOverview`、`ServerForm`、`LogAuditView`、`SettingsView`。
- **并发/交互：** 事件增量以批量方式合入状态；保存期间禁用重复提交；未保存修改通过路由内导航守卫函数与窗口隐藏提示处理。

## Data Models

### 配置模型

```go
type Config struct {
    Listen   ListenConfig            `json:"listen"`
    Defaults DefaultsConfig          `json:"defaults,omitempty"`
    Servers  map[string]ServerConfig `json:"servers"`
}

type ListenConfig struct {
    Port int `json:"port"`
}

type DefaultsConfig struct {
    StartTimeoutMs     int           `json:"startTimeoutMs,omitempty"`
    HandshakeTimeoutMs int           `json:"handshakeTimeoutMs,omitempty"`
    RequestTimeoutMs   int           `json:"requestTimeoutMs,omitempty"`
    Restart            RestartConfig `json:"restart,omitempty"`
}

type RestartConfig struct {
    InitialDelayMs int     `json:"initialDelayMs,omitempty"`
    Multiplier     float64 `json:"multiplier,omitempty"`
    MaxDelayMs     int     `json:"maxDelayMs,omitempty"`
    StableResetMs  int     `json:"stableResetMs,omitempty"`
}

type ServerConfig struct {
    Transport string            `json:"transport"`
    Protocol  string            `json:"protocol,omitempty"`
    Disabled  bool              `json:"disabled,omitempty"`
    Command   string            `json:"command,omitempty"`
    Args      []string          `json:"args,omitempty"`
    Env       map[string]string `json:"env,omitempty"`
    Cwd       string            `json:"cwd,omitempty"`
    URL       string            `json:"url,omitempty"`
    Headers   map[string]string `json:"headers,omitempty"`

    StartTimeoutMs     *int           `json:"startTimeoutMs,omitempty"`
    HandshakeTimeoutMs *int           `json:"handshakeTimeoutMs,omitempty"`
    RequestTimeoutMs   *int           `json:"requestTimeoutMs,omitempty"`
    Restart            *RestartConfig `json:"restart,omitempty"`
}
```

说明：`Env` 与 `Headers` 在内存配置中保存模板原文；构建连接器时再使用展开后的只读副本，避免展开密钥写回配置或快照事件。

### 运行时模型

```go
type InstanceState string // disabled, stopped, starting, running, restarting, stopping

type InstanceSnapshot struct {
    Name              string        `json:"name"`
    Transport         string        `json:"transport"`
    ProtocolConfig    string        `json:"protocolConfig"`
    Era               string        `json:"era,omitempty"`             // legacy | modern
    NegotiatedVersion string        `json:"negotiatedVersion,omitempty"`
    State             InstanceState `json:"state"`
    ManualStop        bool          `json:"manualStop"`
    PID               *int          `json:"pid"`                       // http 为 nil
    StartedAt         *time.Time    `json:"startedAt,omitempty"`
    Restarts          int           `json:"restarts"`
    ActiveSessions    int           `json:"activeSessions"`
    InFlight          int           `json:"inFlight"`
    TotalRequests     uint64        `json:"totalRequests"`
    TotalErrors       uint64        `json:"totalErrors"`
    LastError         string        `json:"lastError,omitempty"`
    CPUPercent        *float64      `json:"cpuPercent"`                // http 为 nil
    MemoryBytes       *uint64       `json:"memoryBytes"`               // http 为 nil
}

type DownstreamSession struct {
    ID               string
    NegotiatedVersion string
    ClientInfo       map[string]any
    ClientCapabilities map[string]any
    Subscriptions    map[string]struct{}
    LogLevel         string // "" 表示未设置
    CreatedAt        time.Time
    Streams          map[string]*SSEStream
    Pending          map[string]UpstreamRequestID // 下游请求 ID -> 上游请求 ID
}

type PendingRequest struct {
    UpstreamID    UpstreamRequestID
    SessionID     string
    DownstreamID  json.RawMessage
    Method        string
    ProgressToken json.RawMessage // 下游原始 progressToken（字符串或整数）；nil 表示未提供
    StartedAt     time.Time
    Timer         *time.Timer // requestTimeoutMs > 0 时存在
}

type AuditEntry struct {
    Timestamp     time.Time `json:"timestamp"`
    Server        string    `json:"server"`
    Session       string    `json:"session"`       // 会话短标识或 "-"
    Method        string    `json:"method"`
    DurationMs    int64     `json:"durationMs"`
    Outcome       string    `json:"outcome"`       // ok | error | cancelled | rejected
    ErrorCode     *int      `json:"errorCode,omitempty"`
    ParamsSummary string    `json:"paramsSummary"`
}

type LogEntry struct {
    Timestamp time.Time `json:"timestamp"`
    Server    string    `json:"server"`
    Level     string    `json:"level"`  // debug | info | warn | error
    Source    string    `json:"source"` // stderr | proxy
    Text      string    `json:"text"`
}
```

### 上游运行模型

```go
type UpstreamRequestID uint64

type InitCache struct {
    Raw              json.RawMessage // 原始 InitializeResult
    NegotiatedLegacy string
    Fingerprint      [32]byte
}

type InstanceRunner struct {
    Name             string
    Config           ServerConfig
    Effective        EffectiveServerConfig // 合并 defaults 并展开后的只读配置
    State            InstanceState
    ManualStop       bool
    Era              Era
    Negotiated       string
    InitCache        *InitCache
    Connector        UpstreamConnector
    Pending          *PendingTable
    StartOnce        *StartFlight
    RestartPolicy    RestartPolicy
    LastError        error
    StartedAt        time.Time
    Restarts         int
}
```

### 环形缓冲与事件批处理

- `RingBuffer[T]` 容量固定为 200（每个实例每条日志/审计各一个缓冲），满时覆盖最旧项；实现提供 `Append`、`Snapshot`、`Clear`，读取返回副本。
- 审计队列按实例批量聚合，单批最多 50 条或 200ms 触发一次事件；日志同样处理；UI 收到事件后按时间戳排序合并。
- 指标采样状态：CPU 百分比基于 gopsutil 进程采样窗口计算，首次采样返回 `null` 或 0，随后更新；进程退出后立即置空。

## Error Handling

| 场景 | 处理策略 | 对外表现 |
|---|---|---|
| 配置文件缺失（非首次）或 JSON 语法错误 | 不启动监听与实例；记录应用级错误；保留 UI 可操作 | UI `app:error` 与配置页错误；MCP 端点不可用 |
| 配置校验失败（字段/环境变量/保留头/端口） | 拒绝保存与热应用，保留旧配置与旧运行状态 | `SaveConfig` 返回字段错误；不写文件 |
| 端口被占用/绑定失败 | 启动时：记录错误，应用继续运行可改端口；保存时：拒绝保存 | UI 错误提示；启动场景监听不可用 |
| stdio 启动失败/可执行文件不存在 | 进入 `restarting`，记录 `lastError`，按退避重试；等待请求超时报错 | `UPSTREAM_UNAVAILABLE` / `UPSTREAM_HANDSHAKE_FAILED`；UI 展示最近错误 |
| 上游握手/探测超时或失败 | 同启动失败；Legacy 不产生缓存、Modern 不置为 running | `UPSTREAM_HANDSHAKE_FAILED`；状态事件与日志 |
| 下游时代/版本不匹配 | 不转发、不做翻译；按组合返回不同错误 | Modern 版本不受支持：HTTP 400 + `-32022`（supported 为 `["2026-07-28"]`）；Modern 访问 Legacy 上游：HTTP 400 非 Modern 错误体以允许回退 initialize；Legacy 访问 Modern 上游：JSON-RPC `PROTOCOL_MISMATCH` 并列出支持版本 |
| 上游协议错误（stdout 非法 JSON、超限行） | 记录截断日志；在飞请求失败；按崩溃路径重启 | `UPSTREAM_PROTOCOL_ERROR` |
| Legacy HTTP 上游 404 会话丢失 | 触发请求失败不重试；重建上游会话；比较指纹处理下游会话 | `UPSTREAM_SESSION_LOST`；后续请求恢复或收到 404 |
| 上游 HTTP 5xx/网络错误 | 视为该请求失败；不自动重试；实例保持运行或根据退出语义重建 | 上游原始 HTTP 语义映射为 `UPSTREAM_UNAVAILABLE`（若无 JSON-RPC 错误体）；记录日志 |
| 请求超过 `requestTimeoutMs` | 取消上游请求并清理映射 | `REQUEST_TIMEOUT` |
| 下游取消（Legacy 通知 / Modern 关流 / 会话 DELETE） | 按 Flow 4/7 映射取消；清理映射与定时器 | 客户端不再收到该请求结果；审计记为 `cancelled` |
| 上游主动请求无唯一在飞客户端 | 立即拒绝，不排队 | 上游收到 JSON-RPC 错误；代理记录审计（rejected） |
| Legacy 会话缺失/未知/关闭 | 缺失 400；未知/关闭 404；不隐式重建下游会话 | HTTP 400/404 |
| 无效 Host/Origin | 403，不读取/不转发请求体 | HTTP 403 |
| 请求体超限/媒体类型错误/批量数组 | 413/415/400 | HTTP 错误响应；可选 JSON-RPC 错误对象 |
| 日志/审计缓冲满 | 覆盖最旧记录；事件队列满时丢弃最旧并计数 | UI 仍可用；不阻塞 MCP 路径 |
| Wails UI 关闭但托盘仍在 | 代理继续运行；窗口重新显示时拉取快照 | 无中断 |
| 应用退出期间收到新请求 | 拒绝新请求并推进关闭 | 连接被拒或明确错误；不遗留子进程 |

## Concurrency and Lifecycle

### 实例状态机

```text
disabled ──(启用)──► stopped ──(首个请求/手动启动)──► starting ──(启动+握手成功)──► running
   ▲                    ▲                              │ 失败                          │
   │                    │                              ▼                               │ 崩溃/退出/会话丢失
   │                    └──(手动停止完成)── stopping ◄── restarting ◄──(退避到期重启)───┘
   └──(禁用)──────────────────────────────────────────────┘
```

- `stopped` 且 `manualStop=false`：允许懒启动；`manualStop=true`：下游请求返回 `PROXY_INSTANCE_STOPPED`，直到手动启动或应用重启（启动时所有实例重置为未手动停止状态）。
- `starting`/`restarting`：新请求等待就绪通道，最长等待 `startTimeoutMs + handshakeTimeoutMs`；超过后返回 `UPSTREAM_UNAVAILABLE`/`UPSTREAM_HANDSHAKE_FAILED`。手动停止/重启或本次启动失败会立即唤醒等待者并返回对应错误；实例在后台继续按退避重试。
- 所有状态迁移由 `instanceRunner.mu` 保护；启动与握手 IO 在该锁外执行；完成结果通过通道回传并再次校验“请求是否已取消/手动停止是否插入”，防止过期启动结果覆盖用户停止。

### 锁与所有权规则

| 共享状态 | 保护机制 | 说明 |
|---|---|---|
| 实例注册表 / 路由表 | `CoreEngine.mu`（RWMutex） | 只在查找、插入、删除与快照复制时持锁 |
| 单实例运行状态、单飞启动 | `instanceRunner.mu` + `StartFlight` 通道 | 启动流程本身在锁外；只允许一个启动者创建连接器 |
| 下游会话表 | `SessionStore.mu` | 会话创建/删除/查找；SSE 流写不持会话表锁 |
| 上游 ID / 进度令牌映射 | `PendingTable.mu` | 分配、查找、删除、超时清理均为 O(1)；不持锁发送 |
| 每会话订阅/日志级别 | `SubscriptionIndex.mu`、`LogLevelIndex.mu` | 变更后计算要与上游同步的差异并在锁外发送 |
| 日志/审计环形缓冲 | 每实例 `RingBuffer` 自带互斥 | 写入与复制快照短临界区；事件发送在锁外 |
| 配置 | `ConfigManager.mu`、`CoreEngine.applyMu` | 热应用串行，先校验/预绑定/写盘，再执行运行时差异 |
| 能力指纹发布 | `instanceRunner.mu` 下更新 `InitCache`，再原子替换会话可见副本 | 下游会话关闭时先标记再关闭流 |

### 顺序与竞态约束

1. **单飞启动**：`ensureRunning` 发现 `StartFlight` 非空时只等待其完成通道；启动者完成握手后写入 `InitCache` 并关闭通道；等待者被唤醒后重新检查实例时代与错误。取消等待不会取消底层启动（启动属于实例而非单请求）。
2. **过期结果丢弃**：每次手动停止/重启递增 `generation`；启动协程完成时若 `generation` 已变化或实例已进入 `stopping`，立即关闭刚创建的连接器，不覆盖状态。
3. **请求映射清理**：请求完成、取消、超时、上游断开、会话关闭都必须经由同一个 `finishPending` 路径删除映射并停止定时器，避免重复响应与 goroutine 泄漏。
4. **SSE 流关闭顺序**：先标记 `closed` 并取消上下文，再关闭流；写路径检测到关闭后直接返回；最终响应发出后再关闭。
5. **通知路由投递**：在锁内取得目标会话/流集合的副本，锁外投递；流已关闭时丢弃并记录调试日志，绝不阻塞协议 goroutine。
6. **能力指纹变化**：COMP-4 在重新握手成功后生成新指纹并交 COMP-3；COMP-3 在会话表上原子关闭旧会话，之后的请求得到 404；并发在建的初始化请求在取得会话创建锁后重新检查指纹版本。

## Security Considerations

- **监听范围：** 仅 `127.0.0.1`；`listen` 只有端口字段，避免误配置为对外监听。
- **Host/Origin：** 按 MCP 2025-11-25 与 2026-07-28 安全建议校验 `Host` 与 `Origin`，拒绝 DNS rebinding 与浏览器跨站请求；不返回 CORS 允许头。无 Origin 的本地 CLI/Agent 请求正常通过。
- **无鉴权风险说明：** 本机其他进程仍可访问回环端口；这是已确认的信任边界（单用户个人电脑）。敏感操作不应在没有操作系统的用户隔离前提下被当作跨用户安全边界。
- **请求输入限制：** 4 MiB 请求体上限；拒绝批量数组与非法媒体类型；名称白名单正则；URL 协议校验；保留头校验；上游响应流使用有界读取与单条大小上限。
- **凭据处理：** 推荐 `${VAR}` 引用环境变量；展开值仅存内存只读副本；配置文件保存模板原文；UI 默认掩码；日志/审计/事件/错误消息不包含展开值；敏感键名递归替换为 `[REDACTED]`。注意这不能阻止上游把密钥写入正常响应内容；代理只保证自身不额外泄漏。
- **配置与管理面：** 管理操作仅通过 Wails 进程内绑定；代理 HTTP 只提供 MCP 端点；Wails 生产构建禁用开发者工具（按 Wails 默认生产行为）。
- **文件写入：** 配置使用同目录临时文件 + 原子替换，避免半写入；配置目录位于用户私有配置目录。Linux/macOS 上若目录权限由系统 umask 决定，文档建议保持用户只读/写权限。
- **进程管理：** 不通过 shell 启动命令，避免命令注入；参数按数组传递；stderr 仅记录为文本，不作为协议或指令执行。

## Performance Targets

| 指标 | 目标 | 验证方式 |
|---|---|---|
| 代理新增延迟（小型非流式 JSON-RPC，本机回环） | p95 ≤ 50 ms（不含上游处理） | Windows 11 基准测试脚本或 Go benchmark，≥1000 次采样 |
| 流式转发 | 收到上游 SSE 事件后立即写出并 flush，不整包缓冲 | 集成测试用带延迟的事件序列验证首事件到达时间 |
| 并发容量 | 每服务器 ≥32 个 Legacy 会话、≥128 个在飞请求通过 `-race` 测试 | 并发端到端测试与竞态检测 |
| 单实例约束 | 任意并发首个请求只产生 1 个 stdio 子进程或 1 个 HTTP 上游逻辑会话 | 进程计数断言与上游初始化计数断言 |
| 指标采集 | 每 2s 更新 CPU/内存；HTTP 上游字段为 `null` | 单元测试与手工验收 |
| 事件推送 | 日志/审计批量延迟 ≤200ms；到 UI 可见不超过 1s | 事件批处理单元测试与手工验收 |
| 内存上界 | 每实例日志/审计各 200 条，单条日志 ≤2048 字节、审计摘要 ≤512 字符；缓冲容量固定 | 环形缓冲属性测试与内存检查 |

说明：50ms 是代理自身新增开销目标，不包含上游进程启动、握手、工具执行或模型调用耗时；首次请求的冷启动时间取决于上游启动速度，受 30s 启动与握手超时预算约束。

## Testing Strategy

### 单元测试

- **COMP-5 配置：** 严格 JSON 解析、未知字段与跨传输字段拒绝、默认值合并与指针覆盖、服务器名称正则、端口边界、URL/保留头校验、`${VAR}` 展开（整段、嵌入、缺失、非法语法）、原子保存失败回滚、配置差异计算。
- **COMP-4 协议：** 时代分类（Legacy initialize、Modern `_meta`、头部不一致）、版本协商与不支持版本拒绝、初始化缓存字段保留与 `protocolVersion` 改写、能力指纹规范化与稳定性、ID 与进度令牌映射/恢复、取消映射、订阅引用计数与日志级别过滤、Modern 头部校验与 Base64 哨兵、错误对象保留。
- **COMP-6 遥测：** 环形缓冲覆盖与并发、敏感键脱敏（递归与不区分大小写）、截断边界、审计开关、事件批处理与背压策略、HTTP 上游指标空值。
- **COMP-3 管理：** 状态机合法迁移、单飞启动、手动停止阻止懒启动、退避计算与稳定重置、能力指纹变化关闭会话决策、HTTP 404 会话丢失处理。
- **COMP-2 处理：** Host/Origin/体积/方法/路径校验、会话创建/替换/删除、SSE 流关闭与并发写安全。

### 集成测试（使用官方 Go SDK 夹具）

使用 `github.com/modelcontextprotocol/go-sdk` 构建四类夹具服务器，并用 SDK 客户端与原始 HTTP/JSON-RPC 客户端测试：

| 夹具 | 覆盖 |
|---|---|
| Legacy stdio（2025-11-25，可参数化旧版本） | 懒启动、上游只初始化一次、语义缓存改写、ID/进度映射、取消、资源订阅与日志过滤、唯一在飞上游主动请求、崩溃重启与指纹 |
| Modern stdio（2026-07-28） | `server/discover`、逐请求 `_meta`、MRTR 透传、`subscriptions/listen`、流式通知、客户端断开取消 |
| Legacy HTTP（Streamable HTTP 有状态） | 会话 ID 转发、GET SSE、405 容忍、404 会话丢失重建、不重试、能力指纹、DELETE 关闭 |
| Modern HTTP（Streamable HTTP 无状态） | 请求头/`_meta` 校验与转发、JSON/SSE 透传、自定义头、`subscriptions/listen` 长流与关闭 |

补充原始测试夹具：拒绝握手的上游、挂起不响应上游、输出非法 JSON 的上游、返回 404 的 HTTP 上游、记录初始化次数的上游。

### 端到端与并发测试

1. **共享单进程：** 并发启动多个 Legacy 客户端与 Modern 客户端（按服务器锁定时代分组），断言同一服务器仅一个子进程（进程计数/夹具启动日志）且上游 `initialize`/`server/discover` 只发生一次。
2. **并发与竞态：** 32 个 Legacy 会话 × 128 个在飞请求混合工具调用、通知、取消、订阅操作，在 `go test -race` 下通过。
3. **故障恢复：** 杀死上游子进程、模拟 HTTP 会话 404、模拟握手超时、模拟 stdout 非法行；验证在飞请求失败不重试、退避重试、指纹相同保留会话并重放订阅、指纹变化关闭会话返回 404。
4. **热应用：** 通过 COMP-5 模拟保存，覆盖新增/修改运行中/修改未运行/禁用/删除/改端口/绑定失败/写入失败，断言路由、会话、上游实例与文件状态。
5. **核心无 Wails 运行：** 测试仅启动 COMP-1 以下组件与 `httptest`/真实回环监听器，验证无需 Wails 窗口即可端到端运行。

### 桌面 UI 验收测试

- Windows 11 上使用 Wails 构建产物手工验收：主窗口默认显示、关闭到托盘、托盘菜单与服务器子菜单、单实例二次启动唤起、开机自启注册与移除（检查系统启动项并清理）、`--config` 路径、`--hidden` 启动。
- 管理面板：服务器增删改与字段校验错误、环境变量/请求头掩码、未保存确认、删除确认、URL 预览/复制、保存热应用效果提示、中文界面与空/错误状态。
- 监控与日志：实时状态变化、CPU/内存对 stdio 显示且 HTTP 为 N/A、日志与审计增量、筛选、清除、审计开关、重启后不保留。
- 退出清理：正常退出后无残留子进程、端口释放、再次启动正常。

### 质量门禁

- `go vet ./...`
- `go test -race ./...`
- 前端类型检查与生产构建（经 Wails 构建流程）
- Windows 11 构建与手工验收清单全部通过
- Linux 与 macOS 至少完成核心包编译与文档步骤评审（不纳入首版运行验收）

## Deployment

### 工具链与依赖

- **Go：** 1.26 及以上。Wails v3.1.0 的 `go.mod` 要求 `go 1.26.0`（toolchain `go1.26.10`）；官方 Go MCP SDK v1.9.1 要求 Go 1.25.0；应以较高者为准。当前工作站观察到 Go 1.24.2 与 Wails CLI 3.0.0-beta.34，实施前需升级 Go 与 Wails CLI。
- **Wails：** v3.1.0（库）与配套 v3 CLI；安装方式按官方文档使用 `go install github.com/wailsapp/wails/v3/cmd/wails3@latest`，以 `wails3 doctor` 校验环境。
- **前端：** Node.js 与 npm（本机已观察到 Node.js v26.9.0）；Wails v3 Vue TypeScript 模板加 Naive UI；不新增 Pinia、Vue Router、ECharts 等依赖。
- **Go 依赖：** `github.com/wailsapp/wails/v3` v3.1.0；`github.com/modelcontextprotocol/go-sdk` v1.9.x（发布时锁定具体补丁版本，如 v1.9.1）；`github.com/shirou/gopsutil/v4`（锁定当前稳定版本）。其余传递依赖由 `go mod tidy` 按上述模块引入，不新增直接第三方依赖。
- **Windows 运行依赖：** WebView2 Runtime（Windows 11 通常已内置），Wails 构建打包工具链（`wails3 package` 生成 NSIS 安装包等）按 Wails v3 文档验证。

### 构建与运行

```bash
# 先决条件检查
wails3 doctor
go version

# 初始化工程时使用 Wails v3 Vue TypeScript 模板（命令细节以 wails3 init --help 为准）
# 开发运行与生产构建/打包
wails3 dev
wails3 build
wails3 package
```

- 核心包与协议测试可在无 WebView 环境执行：`go test -race ./...` 与 `go vet ./...`。
- Windows 11 x64 为验收构建目标；构建产物为带嵌入前端资源的单个桌面可执行文件（安装包可选，由 `wails3 package` 生成）。

### 配置目录与用户数据

| 平台 | 默认配置路径 |
|---|---|
| Windows | `%AppData%\MCPProxy\config.json`（由 `os.UserConfigDir()` 推导） |
| Linux | `$XDG_CONFIG_HOME/MCPProxy/config.json` 或 `~/.config/MCPProxy/config.json` |
| macOS | `~/Library/Application Support/MCPProxy/config.json` |

- 用户数据仅此配置文件；日志、审计、指标均为内存数据，不写入磁盘。
- `--config <path>` 覆盖默认路径；`--hidden` 仅隐藏初始窗口，不改变配置。

### 平台说明

- Windows：验收平台；进程树终止使用 Windows Job Object/系统进程 API 的适配实现；WebView2 运行时为必需项。
- Linux：依赖 WebKitGTK/GTK 等 Wails v3 系统库（以 Wails 官方文档为准）；核心包通过 build tags 使用 POSIX 进程组语义；首版只要求核心包可编译与文档化构建步骤。
- macOS：依赖 Xcode Command Line Tools 与 Wails v3 应用打包流程；核心包使用 POSIX 进程组语义；首版只要求核心包可编译与文档化构建步骤。

### Docker

不适用。MCPProxy 是本地桌面托盘应用，依赖 Wails/WebView 与用户级配置目录，不提供 Docker 镜像或容器化部署。

## Prior Art and References

### 搜索范围声明

检索时间 2026-12-20。已搜索：GitHub（`gh search repos` 与 `gh repo view`，关键词 `mcp proxy`、`mcp stdio http`、`streamable http proxy mcp`）、GitLab（Projects API `mcp proxy`）、Codeberg（Repos API 返回 429，改用 web 搜索检索 `mcp proxy`/`mcp bridge`/`mcp-rs`）、npm registry（`mcp proxy`）、PyPI（`mcp-proxy` 元数据）、crates.io（`mcp-proxy`、`mcp proxy`）。

### 候选总览

| 项目 | 平台 | 链接 | 匹配度 | 最近更新 | License | 一句话评价 |
|---|---|---|---|---|---|---|
| supergateway 4.5.0 | GitHub / npm | https://github.com/supercorp-ai/supergateway | 9/10 | 2026-12-19 | MIT | stdio/Streamable HTTP 桥接与 `processSharing` 单进程共享最接近目标，但为 Node CLI，无 Wails 桌面 UI 与自定义 JSON schema |
| punkpeye/mcp-proxy 6.11.8 | GitHub / npm | https://github.com/punkpeye/mcp-proxy | 8/10 | 2026-12-12 | MIT | TypeScript 单上游多下游多路复用，支持 2025-era 与 2026-07-28，通知过滤与取消处理可参考 |
| tbxark/mcp-proxy 1.8.0 | GitHub | https://github.com/tbxark/mcp-proxy | 7/10 | 2026-12-14 | MIT | Go 多 MCP 服务器聚合与单 HTTP 路由、JSON 配置，可参考配置与路由；双时代与握手缓存行为未确认 |
| sparfenyuk/mcp-proxy 0.15.2 | GitHub / PyPI | https://github.com/sparfenyuk/mcp-proxy | 6/10 | 2026-12-14 | MIT | 传输转换为主（stdio 与 SSE/Streamable HTTP 互转），方向与桌面共享代理不完全一致，协议错误保真可参考 |
| rmcp-proxy 等 Rust crates | crates.io | https://crates.io/crates/rmcp-proxy | 3/10 | 2025-04-24 | 以 crate 元数据为准 | 旧版 stdio↔SSE 双向代理，未覆盖 2026-07-28 与多客户端进程共享 |

Codeberg 上找到的 `KarlGW/mcpbridge`（容器编排代理）、`paerrin/mcp-rs`（工具发现聚合器）、`ReneKrewinkel/mcp_stack`（TOML 单请求包装器）与本项目目标不匹配，不作为设计参考；GitLab 未发现相关可复用实现。

### 逐项说明与可参考点

- **supergateway：** README 说明 `processSharing` 的 `all` 模式让一个进程服务所有客户端，进程只看到网关一个客户端，每个客户端的 `initialize` 由首次握手结果回答，并明确列出共享状态限制；其请求 ID、进度、取消、订阅与日志级别保持各自独立，上游主动请求只在唯一在飞客户端时下发。这验证了单实例共享模型的可行性；本项目不使用其代码，采用 Go 自研并加入 Wails 桌面端、语义化缓存与自定义配置。
- **punkpeye/mcp-proxy：** 单上游连接多下游复用；对 `resources/updated` 按订阅过滤、`notifications/message` 按日志级别过滤、进度与取消重标记；双时代端点的兼容性处理可参考。本项目保留其过滤思路并按自身状态机实现。
- **tbxark/mcp-proxy：** Go 实现的多服务器聚合代理，JSON 配置与路径路由可参考；但其目标是聚合多个服务器到统一接口，而非在单服务器多连接间共享单实例与缓存握手，因此不直接采用。
- **sparfenyuk/mcp-proxy：** 优点在于传输双向转换与 MCP 协议错误保真，但其主要模式是 stdio 客户端连接远程 HTTP 服务器，与本地 Agent 访问共享 stdio 上游的目标方向不同。
- **crates.io / Codeberg 零散项目：** 仅作广度覆盖，无完全匹配候选，不纳入设计。

### 最终建议

**仅参考关键技术，自行开发。** 现有最接近的 `supergateway` 只解决了 CLI/Node 运行时的桥接与进程共享，不满足桌面托盘常驻、Wails 管理监控界面、自定义 JSON schema 与本地安全边界等已确认需求；其余项目在协议时代、多路复用或部署形态上各有缺口。本项目应复用公开规范与社区经验，但保持独立实现与明确依赖边界。

### 主要参考链接

- MCP 2026-07-28 变更说明：https://modelcontextprotocol.io/specification/2026-07-28/changelog
- MCP 2026-07-28 版本协商：https://modelcontextprotocol.io/specification/2026-07-28/basic/versioning
- MCP 2026-07-28 Streamable HTTP：https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/streamable-http
- MCP 2025-11-25 Streamable HTTP：https://modelcontextprotocol.io/specification/2025-11-25/basic/transports
- MCP 2025-11-25 生命周期：https://modelcontextprotocol.io/specification/2025-11-25/basic/lifecycle
- MCP 2026-07-28 发布博客：https://blog.modelcontextprotocol.io/posts/2026-07-28/
- 官方 Go MCP SDK：https://github.com/modelcontextprotocol/go-sdk
- Wails v3 文档：https://v3.wails.io/
- Wails 安装快速开始：https://wails.io/quick-start/installation
- gopsutil：https://github.com/shirou/gopsutil
- Naive UI：https://www.naiveui.com/

## Requirements Traceability

| 需求 | 主要设计章节 | 主要组件 |
|---|---|---|
| REQ-1 | Flow 1、Flow 11、COMP-7、Wails Bridge Contract | COMP-7、COMP-8、COMP-1 |
| REQ-2 | Configuration Schema、COMP-5 | COMP-5、COMP-1、COMP-7 |
| REQ-3 | Flow 9、Error Handling | COMP-5、COMP-1、COMP-2、COMP-3、COMP-7 |
| REQ-4 | Downstream HTTP Endpoint Contract、Flow 3/4/7 | COMP-2、COMP-4、COMP-1 |
| REQ-5 | Flow 2、Flow 8、Concurrency and Lifecycle | COMP-3、COMP-1、COMP-4、COMP-6、COMP-7 |
| REQ-6 | Confirmed Decision Baseline、Upstream Connection Contract、Flow 2/7 | COMP-4、COMP-3、COMP-2、COMP-5 |
| REQ-7 | Flow 3、Flow 4、Flow 5、Upstream Connection Contract | COMP-4、COMP-2、COMP-3、COMP-1 |
| REQ-8 | Flow 4、Flow 5、Flow 7、Proxy Error Codes | COMP-1、COMP-4、COMP-2、COMP-3 |
| REQ-9 | Flow 6、COMP-4 | COMP-1、COMP-4、COMP-2 |
| REQ-10 | Flow 8、Upstream Connection Contract、Error Handling | COMP-4、COMP-3、COMP-2、COMP-6 |
| REQ-11 | Flow 10、Wails Bridge Contract、COMP-8 | COMP-7、COMP-8、COMP-6、COMP-1 |
| REQ-12 | Flow 10、数据模型、COMP-6 | COMP-6、COMP-8、COMP-7 |
| REQ-13 | Flow 9、Wails Bridge Contract、COMP-8 | COMP-8、COMP-5、COMP-7 |
| REQ-14 | Flow 11、Upstream Connection Contract、Deployment | COMP-3、COMP-1、COMP-7、COMP-5 |
| REQ-15 | Security Considerations、Downstream HTTP Endpoint Contract | COMP-2、COMP-5、COMP-6、COMP-8 |
| REQ-16 | Performance Targets | COMP-1、COMP-2、COMP-3、COMP-6 |
| REQ-17 | Concurrency and Lifecycle、Error Handling | COMP-1、COMP-3、COMP-4、COMP-5、COMP-7 |
| REQ-18 | Overview、Deployment、Confirmed Decision Baseline | COMP-1、COMP-5、COMP-7、COMP-8 |
| REQ-19 | Testing Strategy、COMP-1 至 COMP-8 | 全部组件 |
| REQ-20 | Deployment、Platform Notes | COMP-5、COMP-7、COMP-1 |
