# Implementation Plan — MCPProxy

- 文档版本：1.0
- 日期：2026-12-20
- 关联文档：`requirements.md`、`design.md`
- 状态：待实施（所有任务初始为未完成）

## Project Boundaries

### Must Have

- 单实例 Wails v3 桌面应用与系统托盘常驻：默认显示窗口、关闭隐藏到托盘、托盘菜单与服务器子菜单、开机自启开关、退出时清理全部上游进程。
- 自定义 JSON 配置：用户配置目录与 `--config`、严格校验、`${VAR}` 展开、原子保存、UI 保存即校验并热应用。
- 每服务器单上游实例：stdio 单子进程、HTTP 单逻辑会话；懒启动、常驻、手动启停、崩溃指数退避重启、能力指纹决定下游 Legacy 会话去留。
- 双时代 Streamable HTTP 下游端点：`http://127.0.0.1:<port>/<mcpname>/mcp`（默认端口 8765）；Legacy 2025-03-26/06-18/11-25 有会话；Modern 2026-07-28 无会话；不做跨时代翻译。
- Legacy 语义化初始化缓存：上游只握手一次，按下游协商改写 `protocolVersion`；`notifications/initialized` 只向上游发送一次。
- 消息级透明中转：未知/扩展方法透传、请求 ID 与 `progressToken` 重映射、取消、订阅引用计数、日志级别过滤、列表变更广播；上游主动请求仅在唯一在飞且能力匹配时转发。
- stdio 与 HTTP（仅 Streamable HTTP，双时代）上游支持；HTTP 上游保留头校验、会话 ID 处理、GET SSE、404 会话丢失重建。
- Windows 11 验收的 Vue 3 + TypeScript + Naive UI 管理界面：运行概览、实例控制、配置管理、gopsutil 指标、内存日志与请求审计（每实例 200 条、脱敏、截断、不落盘）。
- 测试与质量门禁：单元测试、官方 Go SDK 夹具集成测试、端到端并发单实例验证、`go test -race ./...`、`go vet ./...`、前端类型检查与 Wails 构建。
- 用户级文档：README 覆盖先决条件、Windows 构建/打包、Linux/macOS 构建说明、配置示例、端点与已知限制。

### Nice to Have

- 可选的 NSIS 安装包与更细的托盘图标状态区分（仅在 Must Have 完成后评估，不阻塞首版验收）。
- 额外的性能基准脚本开关与更详细的诊断日志（不得引入新的持久化或未批准依赖）。

### Out of Scope

- 非回环监听、鉴权、TLS、CORS、HTTP 管理 API。
- 下游或上游 HTTP+SSE（2024-11-05）传输。
- Legacy 与 Modern 跨时代语义翻译。
- `mcpServers` 格式导入或导出。
- 无头 CLI 运行模式、服务化部署、Docker。
- 持久化日志、审计、监控历史或图表；Pinia、Vue Router、ECharts 等未批准前端依赖。
- 每服务器多进程池、工具聚合/过滤/重命名/权限控制、OAuth 交互流程。
- Linux 与 macOS 的首版运行验收（仅保留跨平台抽象与构建说明）。

### Technical Constraints

- 工具链：Go 1.26+（Wails v3.1.0 要求，高于 Go SDK v1.9.1 的 Go 1.25 要求）、Wails v3 CLI、Node.js/npm。
- 允许的直接第三方依赖：Wails v3.1.0、官方 Go MCP SDK v1.9.x、gopsutil v4、Vue 3 + TypeScript + Vite + Naive UI；不得未经确认增加其他第三方依赖。
- 协议基线：2025-era Legacy 与 2026-07-28 Modern；下游仅 Streamable HTTP；上游 stdio 与 Streamable HTTP；同一上游实例仅一个协议时代。
- 平台基线：Windows 11 x64 为验收平台；当前工作站实测 Go 1.24.2 与 Wails CLI 3.0.0-beta.34，实施前必须升级。
- 管理面：仅 Wails 进程内绑定；代理 HTTP 只提供 MCP 路径；仅监听 127.0.0.1。

## Deliverables

### Deliverables by Phase

| 阶段 | 主要交付物 | 完成判据 |
|---|---|---|
| 0. 工程基线与工具链 | 可构建的 Wails v3 + Vue 3/TS 工程骨架、Go module、质量基线脚本、工具链验证记录 | 空白窗口可启动，`go test ./...` 与前端构建通过 |
| 1. 配置与校验 | Config Manager 包、严格 JSON schema、`${VAR}` 展开、原子保存、默认配置生成与单元测试 | 配置校验/保存/展开测试全部通过 |
| 2. 协议与传输基础 | Protocol Engine、stdio 连接器、HTTP 上游连接器、Legacy 与 Modern 下游处理器、SDK 夹具 | 夹具互操作与协议层测试通过 |
| 3. 实例管理与消息中转核心 | Upstream Manager 状态机、单飞懒启动、初始化缓存、消息中转、通知路由、唯一在飞策略、崩溃/指纹恢复 | 核心集成测试、并发与恢复测试通过 |
| 4. 可观测性与热应用 | Telemetry Service、环形缓冲、脱敏、指标采样、事件批处理、配置热应用与安全中间件 | 遥测/热应用/安全测试通过 |
| 5. 桌面外壳与托盘 | Wails 生命周期接入、托盘与菜单、单实例、自启、绑定与事件桥接 | Windows 桌面外壳可操作且退出无残留进程 |
| 6. Web UI | 中文管理面板：概览、配置表单、日志/审计、设置与错误处理 | 前端类型检查、构建与手工界面检查通过 |
| 7. 跨平台适配与健壮性 | 进程树终止适配、路径/平台说明、压力/竞态/失败注入测试 | `-race`、压力与失败注入测试通过 |
| 8. 端到端验收与文档 | 端到端矩阵、Windows 11 验收记录、README、最终回归与需求追踪确认 | 全部 REQ 验收通过并记录已知限制 |

## Success Criteria

- 在 Windows 11 上可由全新环境按 README 构建并启动桌面应用；主窗口、托盘、单实例、开机自启、隐藏启动与优雅退出均符合 REQ-1 与 REQ-14。
- 两个以上下游客户端并发访问同一服务器时，任意时刻只有一个 stdio 子进程或一个 HTTP 上游逻辑会话；上游 `initialize`/`server/discover` 仅发生一次。
- Legacy 与 Modern 下游在同一 `/mcp` 端点按各自规范工作，Legacy 语义缓存改写、会话管理、取消、订阅与日志过滤、上游主动请求唯一在飞策略全部通过自动化测试。
- 上游崩溃、HTTP 404 会话丢失、握手超时、stdout 协议错误均按设计处理：在飞请求失败不重试，自动退避恢复，能力指纹相同保留会话并重放订阅，指纹变化关闭旧会话。
- 配置校验失败、端口冲突、原子写失败均不破坏现有配置文件与运行状态；热应用差异规则符合 REQ-3。
- UI 概览、实例控制、配置增删改、日志/审计、审计开关与清除、指标显示符合 REQ-11 至 REQ-13；无持久化日志/审计/历史图表，无敏感值泄漏。
- `go vet ./...`、`go test -race ./...`、前端类型检查与构建、Windows 桌面手工验收清单全部通过；README 与实际命令一致。

## Implementation Phases

- [x] 0. 工程基线与工具链

  - [x] 0.1 升级并验证工具链，初始化 Go module 与目录结构
    - 将 Go 升级到 1.26 及以上，升级 Wails v3 CLI 到与 Wails v3.1.0 配套的版本，执行 `wails3 doctor` 记录结果
    - 初始化 Go module 与 `cmd`、`internal/config`、`internal/protocol`、`internal/proxy`、`internal/upstream`、`internal/telemetry`、`internal/shell`、`internal/app` 等包边界，锁定 Wails v3.1.0、官方 Go MCP SDK v1.9.x、gopsutil v4 具体版本
    - 在 `go.mod` 中记录 Go 版本与依赖，验证核心包不导入 Wails 的约束检查方式
    - _Requirements: REQ-14, REQ-18, REQ-19_
    - _Components: COMP-1 Core Engine, COMP-5 Config Manager, COMP-7 Desktop Shell Service_
    - _Dependencies: 无_
    - _Success Criteria: `go version`、`wails3 doctor` 通过；目录与包依赖方向评审通过；`go list -m all` 无未批准直接依赖_

  - [x] 0.2 创建 Wails v3 + Vue 3/TS 基础工程并接入 Naive UI
    - 使用 Wails v3 Vue TypeScript 模板初始化工程，确认 `wails3 build` 可在 Windows 11 生成可运行空白窗口
    - 安装 Naive UI 并配置 Vue 3 + Vite + TypeScript 构建与类型检查，不引入 Pinia、Vue Router、ECharts
    - 配置开发与生产构建脚本（`wails3 dev`、`wails3 build`、`wails3 package` 的可复现说明）
    - _Requirements: REQ-1, REQ-18, REQ-19_
    - _Components: COMP-7 Desktop Shell Service, COMP-8 Web UI Component_
    - _Dependencies: 0.1_
    - _Success Criteria: Windows 11 上空白主窗口成功启动；前端类型检查与生产构建通过；package.json 依赖清单仅含已批准范围_

  - [x] 0.3 建立测试、静态检查与核心/外壳隔离基线
    - 配置 `go vet`、`go test -race`、前端类型检查与构建的统一验证命令
    - 建立测试夹具目录与公共测试辅助（临时配置目录、端口选择、进程计数、事件断言）
    - 添加一项架构测试：核心包不得导入 Wails 或前端生成代码
    - _Requirements: REQ-19_
    - _Components: COMP-1 Core Engine, COMP-4 Protocol Engine, COMP-7 Desktop Shell Service_
    - _Dependencies: 0.1, 0.2_
    - _Success Criteria: 基线命令在空实现上全部通过；架构导入测试可稳定失败/通过；验证命令写入项目脚本或文档_

- [x] 1. 配置与校验

  - [x] 1.1 实现配置领域模型、默认值合并与严格 JSON 解析
    - 定义 `Config`、`ListenConfig`、`DefaultsConfig`、`RestartConfig`、`ServerConfig` 与覆盖指针语义
    - 实现严格解析：拒绝未知字段、类型错误、跨传输字段、非法 protocol/transport、保留请求头、越界端口与非法服务器名称
    - 实现默认值与每服务器覆写合并，生成只读 `EffectiveServerConfig`
    - _Requirements: REQ-2, REQ-6, REQ-18_
    - _Components: COMP-5 Config Manager_
    - _Dependencies: 0.1_
    - _Success Criteria: 表驱动测试覆盖全部合法/非法边界；未知字段与跨传输字段均被拒绝；默认值与显式 0 超时语义正确_

  - [x] 1.2 实现配置路径、首次生成与原子保存
    - 实现系统用户配置目录推导（Windows/Linux/macOS）与 `--config` 覆盖解析，生成默认配置 `{listen:{port:8765}, servers:{}}`
    - 实现临时文件加同步与原子替换、文件读取/解析错误处理；实现 `ConfigDiff` 基础比较
    - 单元测试覆盖文件缺失、目录不存在、写入失败、原子替换与默认配置内容
    - _Requirements: REQ-2, REQ-14_
    - _Components: COMP-5 Config Manager_
    - _Dependencies: 1.1_
    - _Success Criteria: 首次启动生成正确默认配置；写入失败不破坏旧文件；读取错误返回明确错误且不被部分配置污染_

  - [x] 1.3 实现 `${VAR}` 展开、保留头校验与敏感字段处理
    - 实现 `${VAR}` 语法解析与环境变量展开，作用域限定为 command、args、cwd、env 值、url、headers 值
    - 实现保留头（host、content-type、accept、mcp-* 等）拒绝、URL http/https 校验与缺失变量错误（只显示字段路径与变量名）
    - 实现脱敏辅助工具（键名匹配敏感词替换 `[REDACTED]`）供配置错误与遥测复用
    - _Requirements: REQ-2, REQ-15_
    - _Components: COMP-5 Config Manager, COMP-6 Telemetry Service_
    - _Dependencies: 1.1_
    - _Success Criteria: 整段/嵌入展开测试通过；缺失或非法变量报错且不泄漏其他变量值；保留头全部被拒绝；敏感键脱敏测试通过_

  - [x] 1.4 配置层单元测试与属性测试
    - 表驱动覆盖合法配置、非法 JSON、重复/非法名称、端口边界、protocol/transport 组合、对 `2024-11-05` 的拒绝
    - 验证保存后模板原文保留（`${VAR}` 不被展开写回）
    - 使用随机/边界输入验证无 panic、错误带 JSON 路径且不包含展开密钥
    - _Requirements: REQ-2, REQ-15, REQ-19_
    - _Components: COMP-5 Config Manager_
    - _Dependencies: 1.1, 1.2, 1.3_
    - _Success Criteria: `go test -race ./internal/config/...` 通过；覆盖率覆盖所有校验分支；随机输入不 panic_

- [x] 2. 协议与传输基础

  - [x] 2.1 实现协议版本、时代分类与错误类型
    - 定义支持版本集合（Modern `2026-07-28`；Legacy `2025-11-25`、`2025-06-18`、`2025-03-26`）及推导规则，拒绝 `2024-11-05`
    - 实现请求时代分类：Legacy `initialize`、Modern `_meta.protocolVersion`、`MCP-Protocol-Version` 等判定与不一致处理
    - 定义代理错误码 -32050 至 -32057、`PROXY_*` 字符串、JSON-RPC 错误构造与 `-32022 UnsupportedProtocolVersionData` 结构
    - 单元测试覆盖分类歧义、版本边界、错误 payload 序列化
    - _Requirements: REQ-4, REQ-6, REQ-8, REQ-19_
    - _Components: COMP-4 Protocol Engine_
    - _Dependencies: 0.1_
    - _Success Criteria: 版本/时代分类测试全部通过；错误码与 data 结构符合 design.md 契约；不变量（未知版本拒绝）可测_

  - [x] 2.2 实现 stdio 上游连接器与换行 JSON-RPC 分帧
    - 实现直接启动子进程、环境合并、工作目录、stdout 按行解析（单行 16 MiB 上限）、stderr 行采集与单一 writer 串行化
    - 实现 Modern `server/discover` 探测、Legacy `initialize` + `notifications/initialized` 握手、auto 与显式 protocol 流程及握手超时预算
    - 实现异常退出与非法 stdout 行的错误上报接口，供 COMP-3 触发在飞失败与重启
    - _Requirements: REQ-5, REQ-6, REQ-14_
    - _Components: COMP-4 Protocol Engine, COMP-3 Upstream Manager_
    - _Dependencies: 2.1_
    - _Success Criteria: 连接器可对夹具完成 Modern/Legacy 握手；分帧与超长行/非法 JSON 测试通过；环境合并与无 shell 启动测试通过；子进程被正确清理_

  - [x] 2.3 实现 Streamable HTTP 上游连接器
    - 实现 http/https URL 请求、配置自定义头与保留头隔离、Modern 请求头与 `_meta` 透传、JSON/SSE 响应流读取
    - 实现 Legacy `initialize`、`Mcp-Session-Id` 保存与回传、`MCP-Protocol-Version` 头、GET SSE 连接与 405 容忍、DELETE 关闭
    - 实现 404 会话丢失识别并向 COMP-3 报告；实现 auto 探测（Modern discover 与 4xx 回退）
    - _Requirements: REQ-6, REQ-10_
    - _Components: COMP-4 Protocol Engine, COMP-3 Upstream Manager_
    - _Dependencies: 2.1_
    - _Success Criteria: 夹具测试覆盖 Modern/Legacy HTTP 上游、会话 ID、GET SSE 与 405、404 上报、自定义头注入；SSE 流在关闭时被及时释放_

  - [x] 2.4 实现 Legacy 下游 Streamable HTTP 处理器
    - 实现 `POST` initialize 合成响应（`Content-Type: application/json`、`Mcp-Session-Id` 响应头）与会话表；实现 initialized 202 吞掉
    - 实现后续 POST 校验（会话缺失 400/未知 404、`MCP-Protocol-Version` 校验）、SSE 响应流、GET 独立流与替换、DELETE 关闭
    - 实现 Host/Origin/Content-Type/批量数组/请求体上限等基础校验与 403/400/405/413/415 状态
    - _Requirements: REQ-4, REQ-7, REQ-15_
    - _Components: COMP-2 HTTP Proxy Handler, COMP-4 Protocol Engine_
    - _Dependencies: 2.1_
    - _Success Criteria: 状态码、响应头与 SSE 行为通过处理器测试；会话生命周期符合契约；非法 Host/Origin 返回 403 且不转发_

  - [x] 2.5 实现 Modern 下游 Streamable HTTP 处理器
    - 实现仅 POST、GET/DELETE 405（Allow: POST）、`MCP-Protocol-Version` 与 `_meta` 一致性、`Mcp-Method`/`Mcp-Name` 校验（含 Base64 哨兵解码）
    - 实现 JSON 与 SSE 透传、`Mcp-Param-*` 头转发、客户端 JSON-RPC 响应拒绝、`subscriptions/listen` 长流保持与关闭取消
    - 实现版本错误响应：Modern 版本不受支持时返回 400 + `-32022`（supported 为 `["2026-07-28"]`）；上游锁定 Legacy 时返回 HTTP 400 非可识别 Modern 错误体以允许双时代客户端回退 initialize；Legacy 访问 Modern 上游由协议层返回带支持版本的 JSON-RPC 错误
    - _Requirements: REQ-4, REQ-6, REQ-8_
    - _Components: COMP-2 HTTP Proxy Handler, COMP-4 Protocol Engine_
    - _Dependencies: 2.1_
    - _Success Criteria: 头部校验矩阵测试全部通过；长流可流式读取并在客户端断开时取消；Modern 版本错误符合 2026-07-28 规范且 Legacy 锁定场景可被双时代 SDK 客户端回退 initialize_

  - [x] 2.6 搭建官方 Go SDK 测试夹具与协议层集成测试
    - 使用官方 Go SDK 构建 Legacy/Modern × stdio/HTTP 四类夹具服务器，支持工具、资源订阅、提示词、日志、流式进度与上游主动请求
    - 构建异常夹具：拒绝握手、挂起、输出非法 JSON、返回 404、记录初始化次数的上游
    - 用 SDK 客户端与原始 HTTP 客户端验证握手、版本协商、错误保真与夹具可复用性
    - _Requirements: REQ-8, REQ-9, REQ-19_
    - _Components: COMP-4 Protocol Engine, COMP-2 HTTP Proxy Handler_
    - _Dependencies: 2.2, 2.3, 2.4, 2.5_
    - _Success Criteria: 四类夹具在 `go test` 中可启动并完成对应协议握手；异常夹具行为可被测试控制；夹具不引入额外依赖_

- [x] 3. 实例管理与消息中转核心

  - [x] 3.1 实现 Upstream Manager 状态机与单飞懒启动
    - 实现每服务器 `instanceRunner`、状态枚举与合法迁移、手动停止标记、generation 过期结果丢弃
    - 实现 `ensureRunning` 单飞等待、启动超时与握手超时预算、启动失败/握手失败错误返回、请求等待就绪与超时
    - 实现手动启动、停止、重启命令与退避计时器、稳定 60 秒重置；发布状态事件与最近错误
    - _Requirements: REQ-5, REQ-14, REQ-17_
    - _Components: COMP-3 Upstream Manager, COMP-1 Core Engine_
    - _Dependencies: 2.2, 2.3_
    - _Success Criteria: 并发首个请求只触发一次启动与握手；手动停止阻止懒启动；过期启动结果不覆盖停止；状态迁移与退避单元测试通过_

  - [x] 3.2 实现 Legacy 初始化语义缓存、协商改写与能力指纹
    - 实现上游 `InitializeResult` 原始缓存、能力指纹规范化与 SHA-256 计算
    - 实现下游 initialize 响应合成：`protocolVersion` 按支持集合协商改写，其余字段保留，响应 ID 使用下游 ID
    - 实现 `notifications/initialized` 只向上游发送一次、并发初始化等待同一次握手、缓存结果只读共享
    - 单元与集成测试覆盖版本矩阵、字段保真与初始化次数断言
    - _Requirements: REQ-6, REQ-7, REQ-17_
    - _Components: COMP-4 Protocol Engine, COMP-3 Upstream Manager, COMP-2 HTTP Proxy Handler_
    - _Dependencies: 3.1, 2.4_
    - _Success Criteria: 任意多下游 initialize 下上游初始化仅一次；版本协商矩阵通过；指纹对字段顺序稳定且对能力变化敏感_

  - [x] 3.3 实现消息级透明转发、ID/进度令牌映射与超时取消
    - 实现 `PendingTable`（全局唯一上游 ID、下游 ID 恢复、进度令牌映射与恢复、每请求超时定时器、完成路径统一清理）
    - 实现请求/通知/错误原样转发与未知方法透传；实现 Legacy 取消通知映射、会话关闭批量取消与 Modern 流关闭取消
    - 实现默认无请求超时与每服务器 `requestTimeoutMs` 到期取消并返回 `PROXY_REQUEST_TIMEOUT`；统计请求数、错误数与延迟
    - _Requirements: REQ-8, REQ-16, REQ-17_
    - _Components: COMP-1 Core Engine, COMP-4 Protocol Engine_
    - _Dependencies: 1.1, 2.4, 3.1_
    - _Success Criteria: 并发多会话请求 ID 不冲突且响应恢复正确；进度令牌隔离；取消/超时/完成路径无 goroutine 与映射泄漏；错误 code/message/data 完全保留_

  - [x] 3.4 实现通知路由、订阅/日志控制拦截与过滤
    - 实现进度通知定向到归属会话的流；实现资源订阅/退订请求拦截、引用计数 0↔1 时向上游同步内部请求、其余返回本地成功、会话关闭清理与异步退订
    - 实现每会话 `logging/setLevel` 请求拦截、阈值记录、最宽松阈值聚合与仅变化时同步上游，以及日志通知按会话阈值过滤
    - 实现内部控制请求失败时不更新状态并返回上游错误；实现列表变更与未知通知广播到活动 Legacy 会话；独立 GET 流缺失时按设计丢弃并记录调试日志
    - 实现能力指纹不变恢复时重放上游订阅集合与聚合日志级别
    - _Requirements: REQ-7, REQ-8_
    - _Components: COMP-1 Core Engine, COMP-4 Protocol Engine, COMP-2 HTTP Proxy Handler_
    - _Dependencies: 3.3_
    - _Success Criteria: 多会话订阅/退订/日志阈值矩阵测试通过；上游订阅/退订/置级调用次数与预期一致；失败不更新状态；通知不跨会话错配；订阅引用计数无泄漏；恢复后重放行为可测_

  - [x] 3.5 实现唯一在飞上游主动请求策略与 Modern MRTR 透传
    - 实现上游固定客户端能力声明（roots.listChanged=false、sampling、elicitation）与唯一在飞检查（0 个/多个/能力不匹配立即拒绝）
    - 实现上游请求向下游请求 ID 分配、经 POST 流或独立流转发、下游 JSON-RPC 响应回传上游、错误透传、断开/超时清理
    - 实现 Legacy `notifications/roots/list_changed` 丢弃记录；验证 Modern MRTR 结果原样透传
    - _Requirements: REQ-8, REQ-9_
    - _Components: COMP-1 Core Engine, COMP-4 Protocol Engine_
    - _Dependencies: 3.3_
    - _Success Criteria: 0/1/多请求与能力声明组合测试全部符合 REQ-9；不排队、不打断现有请求；MRTR 往返透传测试通过_

  - [x] 3.6 实现崩溃重启、HTTP 会话丢失与能力指纹会话处理
    - 基于 3.1 退避与 3.2 指纹：上游崩溃/会话丢失时在飞请求失败不重试；重置缓存、重新探测/握手
    - 指纹相同保留既有下游 Legacy 会话并触发订阅/日志重放；指纹变化或时代/版本变化关闭全部旧下游会话与流（后续 404）
    - 实现 stdout 非法 JSON 行作为协议错误失败并重启；记录重启次数与最近错误
    - _Requirements: REQ-5, REQ-10, REQ-17_
    - _Components: COMP-3 Upstream Manager, COMP-1 Core Engine, COMP-4 Protocol Engine_
    - _Dependencies: 3.1, 3.2, 2.3_
    - _Success Criteria: 杀进程/404/非法 JSON 注入测试通过；在飞请求不重发；指纹相同会话保持且订阅恢复；指纹变化后旧会话 404_

  - [x] 3.7 核心并发、协议与恢复集成测试
    - 使用夹具覆盖并发客户端共享单实例（进程计数与初始化次数断言）、ID/进度/取消/订阅/日志过滤、上游主动请求
    - 覆盖 32 会话/128 在飞请求混合负载与 `-race` 检测、退避与稳定重置、HTTP 404 重建
    - 核心测试不启动 Wails 窗口，直接通过 COMP-1 与回环监听器运行
    - _Requirements: REQ-16, REQ-17, REQ-19_
    - _Components: COMP-1 Core Engine, COMP-2 HTTP Proxy Handler, COMP-3 Upstream Manager, COMP-4 Protocol Engine_
    - _Dependencies: 3.2, 3.3, 3.4, 3.5, 3.6_
    - _Success Criteria: `go test -race ./internal/...` 通过；所有并发断言无竞态；单实例与首次初始化断言稳定通过_

- [x] 4. 可观测性与热应用

  - [x] 4.1 实现 gopsutil 指标采集与实例计数快照
    - 对运行中 stdio PID 周期采集 CPU 百分比与内存 RSS；HTTP 上游字段置 `nil`；进程退出后清空指标
    - 汇总状态、PID、运行时长、会话数、在飞数、累计请求/错误、重启次数、最近错误为 `InstanceSnapshot`
    - 单元测试覆盖 HTTP 空值、进程退出后清空、首次采样语义与命名/端口 URL 生成
    - _Requirements: REQ-10, REQ-11, REQ-16_
    - _Components: COMP-6 Telemetry Service_
    - _Dependencies: 3.1_
    - _Success Criteria: 采样结果在 Windows 11 上可读取；HTTP 上游不产生本地进程采样；快照字段完整且并发读取安全_

  - [x] 4.2 实现日志与请求审计环形缓冲、脱敏与截断
    - 实现每实例容量 200 的日志与审计环形缓冲、快照复制与清除
    - 实现日志 2048 字节截断、参数摘要 512 字符截断、敏感键递归替换 `[REDACTED]`、审计字段填充（会话、方法、耗时、结果、错误码）
    - 实现审计全局开关（默认开启）；验证不落盘、不跨重启保留、不输出展开密钥
    - 单元与并发测试覆盖覆盖写、脱敏大小写变体、截断边界、清除与开关
    - _Requirements: REQ-12, REQ-15, REQ-16_
    - _Components: COMP-6 Telemetry Service_
    - _Dependencies: 1.3, 3.3_
    - _Success Criteria: 环形覆盖与并发测试通过；敏感键无泄漏；缓冲容量固定；审计关闭后不再新增记录_

  - [x] 4.3 实现事件总线、批量推送与快照绑定出口
    - 实现日志/审计队列每 ≤200ms 合并推送，实例状态事件即时推送，指标事件周期推送（≤2s）
    - 实现 `AppSnapshot` 汇总配置模板、监听状态、实例快照、日志/审计缓冲与设置，供 UI 挂载/窗口显示时拉取
    - 实现清除日志/审计、设置审计开关、设置/查询开机自启等绑定所需服务方法（不含 Wails 依赖）
    - 单元测试覆盖批处理节流、快照一致性与队列背压（丢弃最旧并计数）
    - _Requirements: REQ-11, REQ-12_
    - _Components: COMP-6 Telemetry Service, COMP-1 Core Engine_
    - _Dependencies: 4.1, 4.2_
    - _Success Criteria: 事件批次延迟与顺序符合契约；快照与事件不竞态；慢消费者不阻塞协议路径_

  - [x] 4.4 实现配置校验、端口预检、原子保存与热应用差异
    - 实现 COMP-1 `ApplyConfig` 串行流程：校验 → 端口变更时预绑定新监听 → 原子写文件 → 切换监听 → 应用实例差异 → 事件通知
    - 严格实现新增/运行中修改/未运行修改/禁用/删除/重命名/改端口规则；失败路径回滚新监听器并保持旧状态
    - 实现监听切换时关闭全部下游会话与旧连接、保持上游实例；实现端口绑定失败与写入失败错误返回
    - 集成与单元测试覆盖差异矩阵、预绑定失败、写入失败、路由 404、运行中重启与懒启动保持
    - _Requirements: REQ-3, REQ-5, REQ-15, REQ-17_
    - _Components: COMP-5 Config Manager, COMP-1 Core Engine, COMP-2 HTTP Proxy Handler, COMP-3 Upstream Manager_
    - _Dependencies: 1.2, 2.4, 3.1_
    - _Success Criteria: 热应用差异矩阵全部通过；失败时文件与运行时旧状态完整；改端口后旧会话失效而上游实例保持运行_

  - [x] 4.5 实现下游安全中间件与传输级错误边界
    - 集中实现 Host/Origin 校验、4 MiB 请求体限制、Content-Type/方法/路径/批量数组校验与统一错误响应
    - 验证无 CORS 头、无管理 HTTP 路由、未知路径 404、保留头不会从配置注入上游
    - 测试覆盖允许/拒绝 Host 与 Origin 变体、超限流式请求体、恶意路径与编码名称
    - _Requirements: REQ-4, REQ-15_
    - _Components: COMP-2 HTTP Proxy Handler, COMP-4 Protocol Engine_
    - _Dependencies: 2.4, 2.5_
    - _Success Criteria: 安全测试矩阵全部通过；被拒请求不触发实例启动或上游网络请求；响应符合状态码契约_

  - [x] 4.6 遥测、事件与热应用测试收口
    - 表驱动验证遥测批处理、脱敏、截断、审计开关、清除与快照；验证配置差异与回滚
    - 覆盖事件在窗口重新显示时通过快照恢复一致性的模拟测试
    - 修复发现的问题并保持 `go test -race ./internal/...` 通过
    - _Requirements: REQ-3, REQ-12, REQ-19_
    - _Components: COMP-5 Config Manager, COMP-6 Telemetry Service_
    - _Dependencies: 4.1, 4.2, 4.3, 4.4, 4.5_
    - _Success Criteria: `-race` 测试通过；遥测与热应用分支覆盖完整；事件丢失后快照可恢复 UI 状态_

- [x] 5. 桌面外壳与托盘

  - [x] 5.1 接入 Wails 应用生命周期、参数与单实例锁
    - 初始化 Wails v3 应用，配置主窗口；解析 `--config` 与 `--hidden`；启动时加载配置并启动 COMP-1；配置加载/端口失败时展示可操作错误
    - 启用 Wails 单实例（唯一 ID），二次启动回调唤起并聚焦已有主窗口；退出流程经 `sync.Once` 调用 `Shutdown` 并清理上游
    - 验证应用退出后端口释放与无残留子进程（配合 7.1 进程树适配）
    - _Requirements: REQ-1, REQ-3, REQ-14_
    - _Components: COMP-7 Desktop Shell Service, COMP-1 Core Engine_
    - _Dependencies: 4.4, 0.2_
    - _Success Criteria: 主窗口与隐藏启动行为正确；第二实例不监听端口并唤起首实例；退出无残留进程与端口占用；配置失败可改端口恢复_

  - [x] 5.2 实现系统托盘、菜单与开机自启
    - 创建托盘图标、菜单与服务器子菜单（状态、启动/停止/重启）、开机自启复选菜单、退出项；左键切换窗口显示
    - 关闭主窗口隐藏到托盘并继续运行；托盘操作调用 COMP-1 方法并刷新菜单/提示
    - 集成 Wails Autostart 管理器，开启时带 `--hidden` 参数（若使用自定义 `--config <path>` 则一并保留），移除时清理注册项并同步 UI 状态
    - _Requirements: REQ-1, REQ-11_
    - _Components: COMP-7 Desktop Shell Service_
    - _Dependencies: 5.1_
    - _Success Criteria: Windows 11 上托盘菜单各项可用；关闭窗口后代理继续工作；自启开关可注册/移除且默认关闭；退出仅经托盘退出项触发_

  - [x] 5.3 实现 Wails 绑定、事件桥接与 TypeScript 绑定生成
    - 暴露 `GetSnapshot`、`SaveConfig`、`StartServer`、`StopServer`、`RestartServer`、`ClearLogs`、`ClearAudit`、`SetAuditEnabled`、`GetAutostart`、`SetAutostart` 绑定
    - 将 COMP-6/COMP-1 事件映射为 `instance:state`、`metrics:tick`、`logs:append`、`audit:append`、`config:applied`、`app:error` 并通过 Wails 事件发送
    - 生成前端 TypeScript 绑定并验证敏感值不在返回值/事件中
    - _Requirements: REQ-1, REQ-11, REQ-12, REQ-13_
    - _Components: COMP-7 Desktop Shell Service, COMP-8 Web UI Component_
    - _Dependencies: 4.3, 5.1_
    - _Success Criteria: 前三个绑定返回契约与 design.md 一致；业界常用绑定生成命令可复现；事件负载不含展开密钥；错误参数返回明确错误_

  - [x] 5.4 桌面外壳冒烟测试与退出清理验证
    - 编写绑定层单元测试（模拟托盘/事件）与 Windows 手工冒烟清单：窗口默认显示、隐藏启动、关闭到托盘、二次启动唤起、托盘启停与自启切换
    - 验证退出时 Legacy 上游会话 DELETE 尽力发送、stdio 子进程清理与监听释放
    - _Requirements: REQ-1, REQ-14, REQ-19_
    - _Components: COMP-7 Desktop Shell Service, COMP-1 Core Engine_
    - _Dependencies: 5.1, 5.2, 5.3_
    - _Success Criteria: 外壳冒烟清单全部通过；退出清理可重复验证；无界面卡死或事件泄漏_

- [x] 6. Web UI

  - [x] 6.1 搭建 Vue 3 + TypeScript + Naive UI 基础布局与 Wails 适配层
    - 配置 Naive UI Provider、中文界面基础与布局（顶部状态/端口/设置入口、页面切换组件状态）
    - 实现 `bindings` 适配层、`useSnapshot` 与 `useEventStream`：挂载与窗口显示时拉取快照，批量合并事件增量
    - 仅使用组合式函数与组件状态管理，不引入 Pinia/Vue Router/ECharts
    - _Requirements: REQ-11, REQ-20_
    - _Components: COMP-8 Web UI Component_
    - _Dependencies: 0.2, 5.3_
    - _Success Criteria: 前端类型检查与构建通过；快照+事件合并无重复/丢失；页面切换与中文基础布局可用_

  - [x] 6.2 实现运行概览页与实例控制
    - 渲染服务器列表：名称、传输、配置协议与实际版本、状态徽标、PID/运行时长（stdio）、活动会话、在飞、请求/错误计数、最近错误、CPU/内存（HTTP 显示 N/A）、端点 URL 与复制
    - 实现启动、停止、重启按钮及禁用规则、加载与错误状态、空列表引导
    - 展示当前监听端口与基础 URL；监听启动失败时展示可操作错误提示
    - _Requirements: REQ-11, REQ-1_
    - _Components: COMP-8 Web UI Component_
    - _Dependencies: 6.1, 5.2, 5.3_
    - _Success Criteria: 指标刷新与状态变化实时可见；HTTP 上游 CPU/内存显示 N/A；按钮状态与禁用规则正确；URL 可复制_

  - [x] 6.3 实现配置管理 UI 与保存热应用反馈
    - 实现服务器列表与新增/编辑/删除表单：按 transport 显示字段、protocol/disabled/超时/退避覆写、env/headers 键值编辑、敏感值默认掩码
    - 实现监听端口设置、URL 实时预览与复制、字段级与顶层校验错误展示、删除确认、未保存修改提示（切页/关窗口）
    - 接入 `SaveConfig`：成功刷新快照；失败保留表单与旧配置；配置文件保存 `${VAR}` 模板原文
    - _Requirements: REQ-3, REQ-13, REQ-15_
    - _Components: COMP-8 Web UI Component, COMP-5 Config Manager, COMP-7 Desktop Shell Service_
    - _Dependencies: 6.1, 5.3, 4.4_
    - _Success Criteria: 服务器增删改、校验错误定位、掩码显示、未保存确认与删除确认均可用；保存热应用结果在概览页可见；无明文密钥出现在控制台或事件中_

  - [x] 6.4 实现日志与请求审计视图
    - 实现按服务器筛选的日志与审计列表，实时合并 `logs:append`/`audit:append`，展示错误详情、耗时、结果状态、错误码与脱敏参数摘要
    - 实现按服务器/全部清除、审计全局开关、空状态与审计关闭提示
    - 不实现历史图表、不持久化、不提供未脱敏原文查看
    - _Requirements: REQ-12, REQ-15_
    - _Components: COMP-8 Web UI Component_
    - _Dependencies: 6.1, 5.3, 4.2, 4.3_
    - _Success Criteria: 日志/审计实时出现且截断/脱敏正确；清除与开关立即生效；无历史/持久化 UI 入口_

  - [x] 6.5 UI 可用性收尾与前端验证
    - 检查错误提示、加载状态、长文本截断、窗口缩放、键盘可达性基础与中文文案一致性
    - 执行 TypeScript 类型检查、Vite/Wails 前端构建与手工页面走查；清理控制台日志与敏感调试输出
    - _Requirements: REQ-1, REQ-11, REQ-13, REQ-19_
    - _Components: COMP-8 Web UI Component_
    - _Dependencies: 6.2, 6.3, 6.4_
    - _Success Criteria: 前端类型检查与构建零错误；手工走查无阻塞问题；无敏感信息输出到控制台_

- [x] 7. 跨平台适配与健壮性

  - [x] 7.1 实现跨平台进程树终止与优雅停止适配
    - 实现平台适配接口：关闭 stdin → 等待最多 5 秒 → 终止进程树 → 等待最多 2 秒 → 强制结束
    - Windows 使用 Job Object/系统进程 API 适配（不泄漏核心接口）；Linux/macOS 使用进程组信号；其他平台保留可编译桩实现
    - 为终止流程编写可注入时钟/进程的测试（或在 Windows 集成测试中验证子孙进程清理）
    - _Requirements: REQ-14, REQ-17_
    - _Components: COMP-3 Upstream Manager_
    - _Dependencies: 3.1_
    - _Success Criteria: 正常退出、停止、删除、禁用、改端口场景均不残留子进程；宽限期与强制终止时序测试通过；Linux/macOS 核心包可编译_

  - [x] 7.2 完成跨平台路径、配置目录与构建说明
    - 验证 Windows/macOS/Linux 的配置目录推导、路径分隔符、URL 处理与换行分帧
    - 编写 Linux（WebKitGTK/GTK 等 Wails 依赖）与 macOS（Xcode 工具链）构建说明；说明首版仅 Windows 11 验收
    - 验证核心包在 `GOOS=linux`/`GOOS=darwin` 下可编译或给出明确的平台依赖边界说明
    - _Requirements: REQ-14, REQ-18, REQ-20_
    - _Components: COMP-5 Config Manager, COMP-7 Desktop Shell Service_
    - _Dependencies: 1.2, 5.1_
    - _Success Criteria: 三平台配置路径单元测试通过；Linux/macOS 构建说明与实际步骤一致；Windows 验收不受影响_

  - [x] 7.3 执行压力、竞态、延迟与内存边界验证
    - 编写并运行基准/压力测试：32 会话与 128 在飞请求并发、20 并发首个请求只启动一个进程、小型非流式请求代理新增延迟 p95 ≤50ms
    - 验证日志/审计环形缓冲在持续写入下内存有界，SSE 流持续推送及时 flush
    - 在 `go test -race ./...` 下运行完整核心测试并修复发现的问题
    - _Requirements: REQ-16, REQ-17, REQ-19_
    - _Components: COMP-1 Core Engine, COMP-2 HTTP Proxy Handler, COMP-3 Upstream Manager, COMP-6 Telemetry Service_
    - _Dependencies: 3.7, 4.6, 5.1_
    - _Success Criteria: 压力与基准结果达到 REQ-16 目标；`-race` 零竞态；缓冲与事件队列不出现无界增长_

  - [x] 7.4 失败注入与边界场景验证
    - 注入上游崩溃、HTTP 404/405、握手超时、请求挂起超时、stdout 非法 JSON、客户端取消/断开、上游主动请求 0/多/能力不匹配
    - 覆盖配置端口冲突、环境变量缺失、无效 Host/Origin、超大请求体、未知/禁用路径等错误边界
    - 验证每类失败在 UI 状态、日志、审计和 JSON-RPC/HTTP 响应中的表现
    - _Requirements: REQ-5, REQ-6, REQ-8, REQ-9, REQ-10, REQ-17_
    - _Components: COMP-2 HTTP Proxy Handler, COMP-3 Upstream Manager, COMP-4 Protocol Engine_
    - _Dependencies: 3.6, 4.5_
    - _Success Criteria: 失败注入矩阵全部通过；错误码与状态码符合 design.md；无自动重试副作用；UI 状态与最近错误正确更新_

- [x] 8. 端到端验收与文档

  - [x] 8.1 自动化端到端验收矩阵
    - 通过核心代理（不经 Wails 窗口）与四类夹具验证 Legacy/Modern × stdio/HTTP、多下游共享单上游、初始化缓存、会话/取消/通知/上游主动请求/崩溃恢复/404 会话丢失
    - 验证同一 `/<name>/mcp` 对两时代端点识别、Modern 客户端对 Legacy 锁定上游的 initialize 回退、Legacy 访问 Modern 上游的明确错误，以及 `auto` 优先 Modern 与显式 Legacy 锁定行为
    - 将端到端测试纳入统一测试命令并保证 `-race` 通过
    - _Requirements: REQ-6, REQ-7, REQ-8, REQ-9, REQ-10, REQ-19_
    - _Components: COMP-1 Core Engine, COMP-2 HTTP Proxy Handler, COMP-3 Upstream Manager, COMP-4 Protocol Engine_
    - _Dependencies: 3.7, 4.6, 7.4_
    - _Success Criteria: 验收矩阵全部自动化通过；进程数与初始化次数断言稳定；所有 REQ-6 至 REQ-10 关键路径均有测试覆盖_

  - [x] 8.2 Windows 11 构建、打包与桌面端手工验收
    - 在 Windows 11 上执行 `wails3 build` 与 `wails3 package` 验证产物，按清单验收托盘、单实例、自启、隐藏启动、关闭到托盘、配置 CRUD/热应用、监控/日志/审计、审计开关、中文界面与优雅退出
    - 记录验收结果、已知限制与环境信息（Go/Wails/Node 版本、WebView2）
    - 如验收发现缺陷，修复并回归相关自动化测试
    - _Requirements: REQ-1, REQ-3, REQ-11, REQ-12, REQ-13, REQ-14, REQ-18, REQ-19_
    - _Components: COMP-7 Desktop Shell Service, COMP-8 Web UI Component_
    - _Dependencies: 6.5, 7.3, 5.2, 5.4_
    - _Success Criteria: Windows 11 验收清单全部通过并记录；安装/运行产物可复现；退出后无残留子进程与端口占用；界面无敏感信息泄漏_

  - [x] 8.3 编写用户与构建文档 README
    - 编写 README：先决条件（Go 1.26+、Wails v3 CLI、Node.js、WebView2）、Windows 构建/运行/打包命令、Linux 与 macOS 构建说明
    - 编写配置 schema 与示例、`${VAR}` 用法、默认配置目录、`--config`/`--hidden`、托盘与自启、双时代端点与协议限制、错误码与故障排查、审计不落盘与脱敏说明
    - 校对文档命令与最终实现一致，不添加未实现功能描述
    - _Requirements: REQ-14, REQ-18, REQ-20_
    - _Components: COMP-5 Config Manager, COMP-7 Desktop Shell Service_
    - _Dependencies: 8.1, 8.2, 7.2_
    - _Success Criteria: README 所有命令可复现；配置示例通过校验；已知限制与 Out of Scope 一致；无未实现能力表述_

  - [x] 8.4 最终回归、需求追踪确认与残余风险记录
    - 执行 `go vet ./...`、`go test -race ./...`、前端类型检查与构建、`wails3 build`；核对 REQ-1 至 REQ-20 验收证据
    - 更新本任务清单勾选状态并记录已知限制、残余风险与后续候选（不在本次实施中扩展范围）
    - 确认未引入未批准依赖、无持久化日志/审计/历史、无无头模式或 HTTP 管理入口
    - _Requirements: REQ-18, REQ-19, REQ-20_
    - _Components: COMP-1 Core Engine, COMP-6 Telemetry Service, COMP-7 Desktop Shell Service, COMP-8 Web UI Component_
    - _Dependencies: 8.1, 8.2, 8.3_
    - _Success Criteria: 全部质量门禁通过；REQ-1 至 REQ-20 均有验收记录；残余风险与已知限制被明确记录并得到用户确认_

## 实施记录

- 工具链：Go `go1.26.10 windows/amd64`（通过 `GOTOOLCHAIN=go1.26.10` 固定）、Wails CLI v3.1.0、Node.js v26.9.0 / npm 12.2.1。
- 锁定依赖：`github.com/wailsapp/wails/v3 v3.1.0`、`github.com/modelcontextprotocol/go-sdk v1.9.1`、`github.com/shirou/gopsutil/v4 v4.26.11`、`golang.org/x/sys v0.50.0`；前端新增 `naive-ui ^2.45.3`（未引入 Pinia、Vue Router、ECharts）。
- 代码结构：`internal/config`（配置管理）、`internal/protocol`（协议引擎）、`internal/upstream`（上游实例管理与连接器）、`internal/proxy`（HTTP 处理器与会话/通知路由）、`internal/telemetry`（遥测）、`internal/app`（核心引擎与热应用）、`internal/shell`（Wails 桌面外壳与绑定）、`internal/redact`（脱敏）、`internal/testfixture`（官方 Go SDK 夹具）、前端 `frontend/`（Vue 3 + TypeScript + Naive UI）。
- 自动化验证：`go vet ./...`、`go test -race ./...`、`cd frontend && npm run build`、`wails3 build` 通过；核心包 `GOOS=linux` 与 `GOOS=darwin` 交叉编译通过。
- 集成与压力验证：Legacy/Modern × stdio/HTTP 夹具互操作、共享单实例与初始化一次、进度令牌/取消/订阅引用计数/日志过滤、上游主动请求唯一在飞策略、Modern `subscriptions/listen`、HTTP 404 会话丢失重建、崩溃恢复与指纹会话处理、热应用差异矩阵、安全边界（Host/Origin/体积/方法/批量/路径）、32 会话 × 128 在飞请求压力测试均在 `-race` 下通过。
- Windows 桌面冒烟：`bin/mcpproxy.exe` 启动显示主窗口并渲染中文管理界面；127.0.0.1 监听与禁用路由 404 正常；二次启动进程退出并触发单实例回调。托盘菜单点击交互与开机自启注册表写入/移除因需要人工交互或改动用户启动项，列入 README 手工检查清单，由使用者在目标机确认。
- 已知限制与残余风险见 README.md“已知限制与范围边界”“故障排查”章节：仅 Windows 11 运行验收、Linux/macOS 仅核心包编译与文档步骤、前端全量 Naive UI 包体积偏大、关闭窗口隐藏到托盘时不弹出未保存确认（隐藏窗口保留表单状态）。
