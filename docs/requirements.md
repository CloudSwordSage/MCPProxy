# Requirements Document — MCPProxy

- 文档版本：1.0
- 日期：2026-12-20
- 状态：已通过 4 轮设计质询确认，作为需求基线
- 关联文档：`design.md`、`tasks.md`

## Introduction

MCPProxy 是一个运行在本机桌面环境的 MCP（Model Context Protocol）代理与上游进程共享工具。它以 Go 编写核心代理，以 Wails v3 桌面应用和系统托盘常驻方式运行，并内嵌 Vue 3 + TypeScript + Naive UI 的管理与监控界面。多个 Agent 或 MCP 客户端连接同一个通用 MCP 服务器时，MCPProxy 为该服务器只保留一个上游实例（一个 stdio 子进程或一个 HTTP 逻辑会话），通过 `http://127.0.0.1:<port>/<mcpname>/mcp` 向上游提供统一入口，将 stdio 与 HTTP 上游以双时代 Streamable HTTP 暴露给下游，并在代理层完成首次初始化、握手结果语义缓存、请求多路复用、通知路由与故障恢复，从而降低多实例重复启动造成的资源占用。

首版以 Windows 11 为构建、运行与验收平台，同时保持代码、配置与进程管理的跨平台抽象，并提供 Linux 与 macOS 的构建说明，但不在首版验收范围内。

## System Context

### Architectural Overview

- **Components：** 核心代理引擎（Core Engine）、HTTP 代理处理器（HTTP Proxy Handler）、上游实例管理器（Upstream Manager）、协议引擎（Protocol Engine）、配置管理器（Config Manager）、可观测性服务（Telemetry Service）、Wails 桌面外壳服务（Desktop Shell Service）、Vue Web 管理界面（Web UI Component）。
- **Data Flow：** Agent/客户端通过 `http://127.0.0.1:<port>/<mcpname>/mcp` 发起 Streamable HTTP 请求；HTTP Proxy Handler 校验本机访问边界并识别协议时代；Core Engine 与 Upstream Manager 按需启动或复用该名称对应的唯一上游实例；Protocol Engine 负责版本协商、语义化初始化缓存、JSON-RPC 标识重映射与通知路由；Telemetry Service 采集指标并把状态、日志与审计事件推送给 Wails 外壳和 Web UI；Config Manager 负责 JSON 配置的校验、原子保存与热应用。
- **Integration Points：** 下游 MCP 客户端（legacy 2025-era 与 modern 2026-07-28 两种时代）、stdio 上游子进程、Streamable HTTP 上游服务器、Wails 绑定与事件通道、操作系统托盘与开机自启能力。MCPProxy 不提供云端服务，也不通过 HTTP 暴露管理接口。
- **Deployment Model：** 本地单用户桌面应用，无服务端部署、无 Docker、无远程管理。

### Prior Art Summary

立项前已对 GitHub、GitLab、Codeberg、npm、PyPI 与 crates.io 做过初步检索。`supergateway` 4.5.0 的进程共享能力、`punkpeye/mcp-proxy` 的单上游多下游多路复用、`tbxark/mcp-proxy` 的 Go 多服务器聚合与路径路由、`sparfenyuk/mcp-proxy` 的传输转换均有参考价值；但它们都无法同时满足本项目的桌面托盘常驻、Wails 管理监控界面、自定义 JSON schema、消息级透明中转、双时代支持、语义化初始化缓存与每服务器单实例常驻等全部要求。经确认采用**自行开发、仅参考现有实现**的路线，详细对比与搜索范围见 `design.md` 的 Prior Art and References 章节。

## Glossary

- **MCP（Model Context Protocol）**：用于连接模型客户端与外部工具、资源、提示词的 JSON-RPC 2.0 协议。
- **Legacy（2025-era）**：通过 `initialize` 请求与 `notifications/initialized` 通知建立会话的协议版本集合；本项目覆盖 Streamable HTTP 下的 `2025-03-26`、`2025-06-18`、`2025-11-25`，不包含只对应 HTTP+SSE 的 `2024-11-05`。
- **Modern（2026-07-28 及以后）**：无 `initialize` 握手与会话的协议时代；每个请求在 `_meta` 中携带协议版本与客户端能力，并支持 `server/discover`、`resultType`、MRTR 与 `subscriptions/listen`。
- **双时代兼容**：下游 `/mcp` 端点同时识别并按规范处理 Legacy 与 Modern 客户端，但同一上游实例只按一个协议时代运行；本项目不做跨时代语义翻译。
- **上游（Upstream）**：MCPProxy 所代理的 MCP 服务器，支持 `stdio` 与 `http`（仅 Streamable HTTP）两种传输。
- **下游（Downstream）**：连接 MCPProxy 的 MCP 客户端（Agent、IDE 或 CLI 工具）。
- **上游实例**：某个配置服务器名称对应的唯一运行时实体。stdio 服务器对应一个受管子进程；HTTP 服务器对应一个受管的上游逻辑会话（modern 下为无状态请求集合，legacy 下为一次初始化后的会话）。
- **Streamable HTTP**：MCP 当前使用的 HTTP 传输，单端点支持 POST，legacy 还支持 GET SSE 流与 DELETE 会话终止；modern `2026-07-28` 为无会话、仅 POST。
- **语义化初始化缓存**：Legacy 模式下，代理仅向上游执行一次 `initialize` 并缓存其能力、`serverInfo`、`instructions` 等语义结果；每个下游的 `initialize` 由代理应答并按该客户端协商改写 `protocolVersion`。
- **能力指纹**：对上游 Legacy 握手语义结果做规范化散列得到的摘要，用于判断上游崩溃重启后已有下游会话是否仍可继续使用。
- **唯一在飞请求**：在某一上游实例中当前只有一个下游请求处于执行中。Legacy 上游主动发起的 sampling、elicitation、roots 请求仅在此条件下转发给该客户端，否则拒绝。
- **消息级透明中转**：代理按原始 JSON-RPC 方法与参数转发，不按工具/资源语义重新注册处理器；仅对握手、会话、请求标识、进度令牌、取消与路由做必要处理。
- **`${VAR}` 展开**：配置中对进程环境变量的引用语法；展开结果仅存在于运行时内存，不回写配置文件。
- **环形缓冲**：固定容量的内存队列，超出容量时覆盖最旧记录；用于每个实例的日志与请求审计。

## Requirements

### REQ-1: 桌面应用、托盘常驻与单实例

**User Story:** As a 同时使用多个 Agent 的本机 MCP 用户，I want 一个常驻托盘且只允许单实例运行的桌面应用，so that 代理可以长期在后台运行、不重复占用端口并能随时从托盘控制。

**Acceptance Criteria:**

1. WHEN 用户正常启动 MCPProxy 且未传入隐藏启动参数，THE MCPProxy SHALL 显示 Wails 主窗口；WHEN 使用隐藏参数启动（开机自启场景），THE MCPProxy SHALL 仅驻留系统托盘而不显示主窗口。
2. WHEN 用户关闭主窗口，THE MCPProxy SHALL 隐藏窗口到系统托盘并继续运行代理与上游实例；THE MCPProxy SHALL 仅在托盘菜单选择退出时终止应用。
3. WHEN 已有一个 MCPProxy 实例运行时再次启动应用，THE MCPProxy SHALL 不启动第二个代理或监听端口，并唤起已有实例的主窗口后退出新进程。
4. THE MCPProxy SHALL 提供托盘菜单，至少包含打开主界面、按服务器列出的状态与启动/停止/重启子菜单、开机自启开关以及退出。
5. THE MCPProxy SHALL 默认关闭开机自启；WHEN 用户在托盘或设置中开启开机自启，THE MCPProxy SHALL 使用平台原生登录启动机制注册带隐藏启动参数的自启项，若当前通过 `--config` 使用自定义配置路径则同时保留该参数；关闭自启时 SHALL 移除注册项。
6. WHEN 用户通过托盘退出应用，THE MCPProxy SHALL 停止 HTTP 监听、关闭全部下游会话，并在宽限期内优雅终止所有上游子进程后再退出。

**Components Involved:** COMP-1, COMP-2, COMP-3, COMP-7, COMP-8

### REQ-2: JSON 配置文件与结构

**User Story:** As a 需要维护多个 MCP 服务器的本机用户，I want 使用一个结构明确且可严格校验的 JSON 文件描述监听端口与服务器，so that 配置可手工阅读、可版本化且不会因拼写错误静默失效。

**Acceptance Criteria:**

1. THE MCPProxy SHALL 默认从系统用户配置目录下的 `MCPProxy/config.json` 读取配置（Windows 为 AppData 下的用户配置目录，Linux 为 XDG 配置目录，macOS 为 Application Support），并 SHALL 支持通过命令行参数 `--config <path>` 指定其他配置文件。
2. WHEN 首次启动且目标配置文件不存在，THE MCPProxy SHALL 创建目录并生成包含默认监听端口 `8765` 与空服务器映射的默认配置。
3. THE MCPProxy SHALL 接受且仅接受以下顶层字段：`listen`（仅 `port`，范围 1 至 65535，默认 8765）、`defaults`（启动超时、握手超时、请求超时与重启退避默认值）、`servers`（以服务器名称为键的映射）；THE MCPProxy SHALL 拒绝未知字段、跨传输类型的字段、保留的 HTTP 协议请求头以及非法服务器名称。
4. THE MCPProxy SHALL 要求服务器名称匹配 `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`，并 SHALL 为每个服务器读取 `transport`（`stdio` 或 `http`）、`protocol`（`auto`、`2026-07-28`、`2025-11-25`、`2025-06-18` 或 `2025-03-26`，拒绝 `2024-11-05`）、`disabled`、超时与重启参数覆写；stdio 字段为 `command`、`args`、`env`、`cwd`，HTTP 字段为 `url`、`headers`。
5. THE MCPProxy SHALL 将 `${VAR}` 展开应用于 `command`、`args` 各元素、`cwd`、`env` 各值、`url` 与 `headers` 各值；IF 引用的环境变量缺失或语法非法，THEN THE MCPProxy SHALL 在配置校验阶段返回包含字段路径的错误且不打印任何密钥值。
6. THE MCPProxy SHALL 在保存配置时保持 `${VAR}` 模板原文、不写入展开后的密钥，并 SHALL 使用同目录临时文件加原子替换写入配置；WHEN 配置文件读取或解析失败，THE MCPProxy SHALL 向 UI 显示明确错误且不使用部分配置启动代理。
7. THE MCPProxy SHALL 仅在应用启动与 UI 保存时加载配置；外部直接修改配置文件不被热监听，运行时以最近一次成功加载或保存的配置为准。

**Components Involved:** COMP-5, COMP-1, COMP-7

### REQ-3: 配置校验与热应用

**User Story:** As a 在桌面界面中调整服务器配置的用户，I want 保存前完成校验并且保存后只影响相关实例，so that 配置错误不会破坏正在运行的代理，也不需要重启整个应用。

**Acceptance Criteria:**

1. WHEN 用户在 UI 中保存配置，THE MCPProxy SHALL 先完成全量模式校验、环境变量展开校验、保留请求头校验与端口可用性预检；IF 任一校验失败，THEN THE MCPProxy SHALL 保留旧配置与全部运行中实例、不覆盖配置文件，并返回可定位到字段的错误列表。
2. WHEN 配置变更仅涉及监听端口，THE MCPProxy SHALL 先成功绑定新端口、原子写入配置、切换监听并关闭旧监听；IF 新端口绑定失败，THEN 配置与旧监听保持不变。
3. WHEN 配置保存成功，THE MCPProxy SHALL 按差异应用：新增或由禁用转启用的服务器保持懒启动；运行中被修改的服务器立即重启；未运行的被修改服务器保持未启动并采用新配置；被删除或被禁用的服务器立即停止并从路由移除，其既有下游会话失效。
4. WHEN 监听端口切换成功，THE MCPProxy SHALL 关闭所有下游 HTTP 会话与旧连接并保持上游实例运行，使客户端可按新端口重新连接。
5. THE MCPProxy SHALL 在配置保存与热应用完成后通过事件通知 Web UI 刷新快照，并 SHALL 在实例重启或停止失败时在对应服务器状态中展示错误。

**Components Involved:** COMP-5, COMP-1, COMP-2, COMP-3, COMP-7

### REQ-4: 下游 HTTP 端点与路由

**User Story:** As a 需要把本地 MCP 服务器接入多个 Agent 的用户，I want 每个服务器以稳定的本机 URL 暴露，so that 不同客户端可以配置同一入口并共享同一上游。

**Acceptance Criteria:**

1. THE MCPProxy SHALL 仅监听 `127.0.0.1:<port>`，并 SHALL 为每个已启用服务器暴露 `POST|GET|DELETE /<mcpname>/mcp`（modern 仅 `POST`）；监听主机不可配置，端口来自配置且默认 8765。
2. WHEN 请求路径指向不存在、名称非法或已禁用的服务器，THE MCPProxy SHALL 返回 HTTP 404；WHEN 请求方法不被对应端点支持，THE MCPProxy SHALL 返回 HTTP 405 并包含 `Allow` 响应头。
3. THE MCPProxy SHALL 校验 `Host` 仅允许 `127.0.0.1:<port>` 或 `localhost:<port>`，并 SHALL 校验可选 `Origin` 仅允许与当前端点同源的 `http://127.0.0.1:<port>` 或 `http://localhost:<port>`；IF 校验失败，THEN THE MCPProxy SHALL 返回 HTTP 403 且不附加 CORS 响应头。
4. THE MCPProxy SHALL 将单个请求体限制为 4 MiB，超出时返回 HTTP 413；THE MCPProxy SHALL 仅接受 `Content-Type: application/json` 的单个 JSON-RPC 请求或通知，非法类型返回 415，批量 JSON-RPC 数组返回 400。
5. THE MCPProxy SHALL 在同一 `/<mcpname>/mcp` 端点上识别 Legacy 与 Modern 客户端，并根据该服务器当前锁定的上游协议时代处理；IF Legacy 下游访问仅锁定 Modern 的上游，THEN THE MCPProxy SHALL 返回包含支持版本信息的 JSON-RPC 错误；IF Modern 下游访问锁定 Legacy 的上游，THEN THE MCPProxy SHALL 返回 HTTP 400 且响应体不是可识别的 Modern JSON-RPC 错误（纯文本说明兼容边界与需要 Legacy initialize），以便双时代客户端按 2026-07-28 规范回退到 Legacy initialize；THE MCPProxy SHALL 不进行跨时代翻译。
6. THE MCPProxy SHALL 默认不对转发请求设置总超时；启动与握手默认超时均为 30 秒，并 SHALL 允许按服务器覆写启动超时、握手超时与请求超时；WHEN 下游断开连接或取消请求，THE MCPProxy SHALL 按对应协议规则取消上游请求。

**Components Involved:** COMP-2, COMP-4, COMP-1

### REQ-5: 单上游实例与生命周期管理

**User Story:** As a 希望多个会话共享同一个通用 MCP 服务器的用户，I want 每个配置服务器在任意时刻只有一个实际运行的上游实例，so that 多连接不会重复拉起进程或重复占用资源。

**Acceptance Criteria:**

1. THE MCPProxy SHALL 对每个已启用的 `stdio` 服务器在任意时刻最多保持一个上游子进程，对每个 `http` 服务器最多保持一个受管上游逻辑会话；WHEN 多个首个请求并发到达，THE MCPProxy SHALL 合并启动流程并只发起一次启动与握手。
2. WHEN 第一个需要该服务器的下游请求到达，THE MCPProxy SHALL 懒启动该上游实例并保持其常驻，直到被手动停止、禁用、删除或应用退出。
3. WHEN 用户在 UI 或托盘对服务器执行启动、停止或重启，THE MCPProxy SHALL 立即更新目标状态；被手动停止的实例在用户再次启动或应用重启前不因下游请求而懒启动，相关请求返回明确的停止错误；禁用实例的路由返回 404。
4. WHEN 上游子进程意外退出或上游连接异常中断，THE MCPProxy SHALL 使所有在飞请求以错误结束且不自动重试，随后按指数退避自动重启上游（初始延迟 1 秒、倍率 2、上限 30 秒，连续稳定运行 60 秒后重置退避）；重试持续至手动停止或应用退出。
5. WHEN 请求到达处于启动中或重启退避中的实例，THE MCPProxy SHALL 最多等待启动超时与握手超时之和（默认 60 秒）直到实例就绪；IF 超时或启动失败，THEN THE MCPProxy SHALL 返回上游不可用或握手失败错误。
6. WHEN 上游为 Legacy 且崩溃重启或会话重建完成，THE MCPProxy SHALL 重新执行上游握手并比较能力指纹：指纹不变时保留既有下游 Legacy 会话，指纹变化时关闭全部既有下游 Legacy 会话使后续请求返回 404 并由客户端重新初始化。
7. THE MCPProxy SHALL 在状态、日志与 UI 中记录实例状态、PID（仅 stdio）、启动时间、重启次数与最近错误，并 SHALL 在进程启动失败、握手失败与崩溃循环时保持可诊断。

**Components Involved:** COMP-3, COMP-1, COMP-4, COMP-6, COMP-7

### REQ-6: 双时代协议支持与上游时代选择

**User Story:** As a 同时连接旧版与新版 MCP 客户端的用户，I want 代理端点按规范支持两个协议时代并按服务器锁定上游时代，so that 新旧客户端都能在明确的兼容边界内工作。

**Acceptance Criteria:**

1. THE MCPProxy SHALL 在 `/mcp` 上支持 Legacy Streamable HTTP 版本 `2025-03-26`、`2025-06-18`、`2025-11-25` 与 Modern 版本 `2026-07-28`；THE MCPProxy SHALL 不支持下游 `2024-11-05` 的 HTTP+SSE 传输。
2. THE MCPProxy SHALL 为每个服务器读取 `protocol` 配置：默认 `auto`；`auto` 在首次启动时先探测上游是否支持 `2026-07-28`，支持则锁定 Modern，否则回退到 Legacy 初始化并取双方共同支持的最高 Legacy 版本；显式值 `2026-07-28`、`2025-11-25`、`2025-06-18`、`2025-03-26` 直接锁定对应版本，`2024-11-05` 在配置校验阶段被拒绝。
3. WHEN `auto` 因上游支持 Modern 而锁定 `2026-07-28`，THE MCPProxy SHALL 对 Legacy 下游返回明确的不兼容错误；需要服务 Legacy 下游时用户 SHALL 能将 `protocol` 显式锁定为某个 Legacy 版本。
4. WHEN Modern 下游请求的协议版本不受支持，或 Modern 请求头校验失败，THE MCPProxy SHALL 按 2026-07-28 规范返回 HTTP 400 与 `UnsupportedProtocolVersionError`（错误码 -32022）或对应头部校验错误；WHEN Modern 下游访问锁定 Legacy 的上游，THE MCPProxy SHALL 返回 HTTP 400 且响应体为纯文本或非可识别 Modern JSON-RPC 错误体以便客户端回退 initialize；WHEN Legacy 下游访问仅支持 Modern 的上游，THE MCPProxy SHALL 返回包含支持版本信息的 JSON-RPC 错误。
5. THE MCPProxy SHALL 仅支持同代直通：Modern 下游只与 Modern 上游通信，Legacy 下游只与 Legacy 上游通信；THE MCPProxy SHALL 不实现 Legacy 与 Modern 之间的语义翻译或双向转换。
6. THE MCPProxy SHALL 支持 `stdio` 与 `http` 上游使用同一版本范围：Legacy `2025-03-26` 至 `2025-11-25` 与 Modern `2026-07-28`；HTTP 上游仅使用 Streamable HTTP，不实现 HTTP+SSE，并在配置校验阶段拒绝 `2024-11-05`。

**Components Involved:** COMP-4, COMP-3, COMP-2, COMP-5

### REQ-7: Legacy 初始化语义缓存与下游会话

**User Story:** As a 希望多个 Legacy 客户端共享同一上游握手的用户，I want 代理只向上游初始化一次并把握手语义结果复用于各下游会话，so that 上游不会被重复初始化且每个客户端仍获得符合自身版本协商的应答。

**Acceptance Criteria:**

1. THE MCPProxy SHALL 在某个上游实例首次需要 Legacy 握手时仅向上游发送一次 `initialize`，并在其成功后仅发送一次 `notifications/initialized`；并发的首个下游初始化请求 SHALL 等待同一次握手结果。
2. THE MCPProxy SHALL 缓存上游 `InitializeResult` 中的 `capabilities`、`serverInfo`、`instructions` 及其他字段，并 SHALL 为每个下游 `initialize` 生成响应：响应标识使用下游请求 ID，`protocolVersion` 按下游请求版本在代理支持的 Legacy 版本集合内协商改写，其余语义字段保持上游缓存值；下游客户端的 `clientInfo` 与能力不转发给上游。
3. THE MCPProxy SHALL 在 Legacy 模式下为每个下游会话分配密码学随机的 `Mcp-Session-Id`（可见 ASCII），并在初始化响应后要求该会话的后续请求携带该标识；缺失会话标识返回 400，未知或已终止返回 404。
4. THE MCPProxy SHALL 接受下游 `notifications/initialized` 并返回 HTTP 202，但不向上游转发；THE MCPProxy SHALL 为每个 Legacy 下游会话维护独立的订阅集合、日志级别、待处理请求映射与 SSE 流。
5. THE MCPProxy SHALL 支持 Legacy 下游通过 `GET /<mcpname>/mcp` 建立独立 SSE 通知流（每个会话至多一个活动独立流，新流替换旧流），并通过 `DELETE /<mcpname>/mcp` 仅终止该下游会话并返回 204，不影响上游实例与其他下游会话。
6. THE MCPProxy SHALL 默认不因空闲超时关闭下游 Legacy 会话；下游会话仅在客户端 DELETE、服务器被禁用/删除、监听端口变更、能力指纹变化或应用退出时失效。

**Components Involved:** COMP-4, COMP-2, COMP-3, COMP-1

### REQ-8: 消息级透明中转与多路复用

**User Story:** As a 使用任意方法与扩展能力的 MCP 用户，I want 代理原样转发 JSON-RPC 消息并正确处理多会话并发，so that 共享同一上游不会丢失方法、参数、错误或通知。

**Acceptance Criteria:**

1. THE MCPProxy SHALL 转发 Legacy 与 Modern 请求的原始方法名、参数、结果与错误结构，保留上游错误码、错误消息与 `error.data`；未知方法、实验方法或扩展方法 SHALL 同样被转发。
2. THE MCPProxy SHALL 为跨下游共享的上游连接分配全局唯一的上游请求 ID，并在响应返回时恢复为各下游会话的原始请求 ID；THE MCPProxy SHALL 同步映射 `_meta.progressToken`，使进度通知只回到发起该请求的下游会话并使用其原始进度令牌。
3. WHEN Legacy 下游发送 `notifications/cancelled`，THE MCPProxy SHALL 将映射后的取消通知发往上游；THE MCPProxy SHALL 不把 Legacy 下游 POST 流断开单独视为取消，但在会话 DELETE、会话关闭或应用退出时取消该会话的在飞请求；WHEN Modern 下游关闭响应流，THE MCPProxy SHALL 按 2026-07-28 规范取消对应上游请求。
4. THE MCPProxy SHALL 将请求相关的进度通知发送到所属请求的响应流或所属会话；THE MCPProxy SHALL 拦截 Legacy 下游的 `resources/subscribe`、`resources/unsubscribe` 与 `logging/setLevel`，维护每会话订阅集合与日志阈值，仅在订阅引用计数由 0 变 1 或由 1 变 0、以及活动会话最宽松日志阈值变化时向上游发送代理内部请求，其余情况在本地返回成功；IF 内部上游请求失败，THEN 不更新对应状态并向下游返回上游错误；THE MCPProxy SHALL 将资源更新通知仅发送给已订阅对应 URI 的会话，将日志通知按各会话阈值过滤；将工具/资源/提示词列表变更通知及其他未识别通知广播给全部活动 Legacy 会话。
5. THE MCPProxy SHALL 在 Modern 模式下逐请求转发 `_meta` 与协议请求头，透传 JSON 或 SSE 响应、MRTR 结果与 `subscriptions/listen` 长流；THE MCPProxy SHALL 不额外创建会话，并对 Modern 端点的 GET 与 DELETE 返回 405。
6. WHEN 上游崩溃、上游 HTTP 会话丢失或请求超时，THE MCPProxy SHALL 使受影响的在飞请求以明确的 JSON-RPC 错误结束且不自动重试；默认请求超时为 0（不限制），配置了 `requestTimeoutMs` 时对普通转发请求在到期后 SHALL 取消上游对应请求并返回 `PROXY_REQUEST_TIMEOUT`；Legacy GET SSE 与 Modern `subscriptions/listen` 长连接不受请求超时限制，由下游关闭或会话关闭终止。

**Components Involved:** COMP-1, COMP-4, COMP-2, COMP-3

### REQ-9: Legacy 上游主动请求策略

**User Story:** As a 共享单上游进程的用户，I want 上游主动发起的采样、引导与 roots 请求只在归属明确时转发，so that 多个下游会话并存时不会把某个客户端的交互错配给另一个客户端。

**Acceptance Criteria:**

1. THE MCPProxy SHALL 在上游 Legacy `initialize` 中声明固定客户端能力 `roots`（`listChanged` 为 false）、`sampling` 与 `elicitation`，以表明代理可处理这些上游主动请求。
2. WHEN Legacy 上游向客户端发送 `sampling/createMessage`、`roots/list` 或 `elicitation/create` 请求，THE MCPProxy SHALL 仅在该实例当前恰好有一个下游请求处于在飞状态、且该请求所属下游会话声明了对应客户端能力时，将其转发给该下游客户端并回传其响应或错误。
3. IF 上游主动请求到达时在飞下游请求数为 0 或大于 1，或唯一在飞客户端未声明对应能力，THEN THE MCPProxy SHALL 立即向上游返回 JSON-RPC 错误且不排队等待、不中断现有下游请求。
4. WHEN 被转发的上游主动请求在等待下游响应期间客户端断开或超时，THE MCPProxy SHALL 向上游返回错误并释放映射；配置了请求超时时该等待受请求超时约束。
5. THE MCPProxy SHALL 将 Legacy 下游发来的 `notifications/roots/list_changed` 丢弃并记录调试日志，不向上游转发；Modern 2026-07-28 的 MRTR 结果属于正常响应透传，不适用唯一在飞限制。

**Components Involved:** COMP-1, COMP-4, COMP-2

### REQ-10: HTTP 上游管理

**User Story:** As a 希望把远程 Streamable HTTP MCP 服务器也交由同一桌面应用集中管理的用户，I want 代理按双时代规范维护 HTTP 上游连接，so that 本地 Agent 仍通过统一的本机 URL 访问远程上游。

**Acceptance Criteria:**

1. THE MCPProxy SHALL 支持 `http` 上游的 `http` 与 `https` URL，并在每次上游请求中附加配置的自定义请求头；配置中的协议保留头（如 `Content-Type`、`Accept`、`MCP-Protocol-Version`、`Mcp-*`、`Mcp-Session-Id`、`Host`、`Content-Length`、`Transfer-Encoding`）SHALL 在配置校验阶段被拒绝。
2. WHEN 探测或握手确定上游为 Legacy，THE MCPProxy SHALL 仅初始化一次、保存上游返回的 `Mcp-Session-Id`（如有）与协商版本、在后续请求中携带该会话标识和 `MCP-Protocol-Version`，并在上游支持时建立 GET SSE 流接收通知与主动请求；上游对 GET 返回 405 时 SHALL 继续只用 POST 工作。
3. WHEN Legacy HTTP 上游对携带会话标识的请求返回 404，THE MCPProxy SHALL 使该在飞请求失败且不重试、将上游会话标记为丢失并重新初始化新会话，然后按能力指纹决定是否关闭既有下游 Legacy 会话。
4. WHEN 上游为 Modern，THE MCPProxy SHALL 以无状态方式逐请求 POST 上游 URL，转发 `MCP-Protocol-Version`、`Mcp-Method`、`Mcp-Name`、`Mcp-Param-*` 等请求头与 `_meta`，并透传 JSON 或 SSE 响应及 `subscriptions/listen` 长流，在客户端断开时关闭上游流。
5. THE MCPProxy SHALL 在关闭或重启 HTTP 上游实例时尽力发送 Legacy 会话 DELETE，并关闭所有未完成的上游响应流。
6. THE MCPProxy SHALL 仅在 UI 中把 HTTP 上游作为远程服务器展示状态、会话数、请求计数与错误；PID、CPU 与内存指标显示为不适用（N/A），不尝试启动本地进程。

**Components Involved:** COMP-4, COMP-3, COMP-2, COMP-6

### REQ-11: UI 运行概览与实例控制

**User Story:** As a 需要随时了解代理运行情况的用户，I want 在桌面界面看到所有服务器的实时状态与关键指标并能手动启停，so that 我能快速发现故障并控制上游实例。

**Acceptance Criteria:**

1. THE MCPProxy SHALL 在运行概览页列出全部已配置服务器，显示名称、传输类型、配置协议与实际锁定协议版本、运行状态、PID 与运行时长（仅 stdio）、活动 Legacy 会话数、在飞请求数、累计请求数、累计错误数、最近错误、CPU 使用率与内存占用（仅 stdio，HTTP 显示 N/A）。
2. THE MCPProxy SHALL 在每行展示对应端点 URL `http://127.0.0.1:<port>/<mcpname>/mcp` 并提供复制操作。
3. THE MCPProxy SHALL 为每个服务器提供启动、停止、重启操作，并 SHALL 根据服务器是否禁用及当前状态禁用非法操作；操作结果 SHALL 通过事件反映到列表与详情。
4. THE MCPProxy SHALL 通过 Wails 事件实时推送实例状态变化，指标快照刷新间隔不超过 2 秒；断线重连或窗口重新显示时 SHALL 重新拉取完整快照。
5. THE MCPProxy SHALL 显示当前监听端口与基础 URL；WHEN 应用启动时端口绑定失败，THE MCPProxy SHALL 在 UI 中显示错误且保持应用可操作以修改端口。
6. THE MCPProxy SHALL 使用中文界面文本，并在空服务器列表、加载中、服务不可用与操作失败时显示明确状态或提示。

**Components Involved:** COMP-7, COMP-8, COMP-6, COMP-1

### REQ-12: UI 日志与请求审计

**User Story:** As a 需要排查共享上游问题的用户，I want 在界面中查看每个实例的最近日志与请求摘要并能清除或关闭审计，so that 我能定位错误而不把敏感数据落盘。

**Acceptance Criteria:**

1. THE MCPProxy SHALL 为每个服务器在内存中保留最多 200 条日志与 200 条请求审计记录，环形覆盖最旧记录；日志字段至少包含时间、级别、来源（上游 stderr 或代理）与文本，审计字段至少包含时间、会话标识、方法、耗时毫秒、结果状态、错误码与参数摘要。
2. THE MCPProxy SHALL 将日志单行截断至 2048 字节、参数摘要截断至 512 字符，并对键名匹配敏感词模式（不区分大小写包含 token、secret、password、passwd、authorization、cookie、api_key、apikey、credential）的递归值替换为 `[REDACTED]`。
3. THE MCPProxy SHALL 仅在内存中保存日志与审计，不落盘、不跨应用重启保留，也不提供历史图表或持久化统计。
4. THE MCPProxy SHALL 默认开启请求审计；用户 SHALL 能在设置中全局关闭审计，关闭后不再新增审计记录；用户 SHALL 能按服务器或全部清除日志与审计，清除操作不影响运行中实例。
5. THE MCPProxy SHALL 以不超过 1 秒的批处理延迟把新增日志与审计事件推送到 UI，并 SHALL 在 UI 中支持按服务器筛选与查看错误详情。
6. THE MCPProxy SHALL 不对任何日志、审计、UI 事件或错误消息输出 `${VAR}` 展开后的密钥值。

**Components Involved:** COMP-6, COMP-8, COMP-7

### REQ-13: UI 配置管理

**User Story:** As a 希望不直接手改 JSON 就能维护服务器的用户，I want 在桌面界面中新增、编辑和删除服务器并即时看到校验结果，so that 配置维护更安全且马上生效。

**Acceptance Criteria:**

1. THE MCPProxy SHALL 提供服务器列表与新增、编辑、删除表单，按传输类型显示对应字段（stdio 的 command、args、env、cwd；HTTP 的 url、headers），并支持 `protocol`、`disabled`、启动/握手/请求超时与重启退避参数覆写。
2. THE MCPProxy SHALL 支持 `env` 与 `headers` 的键值编辑，对环境变量值与自定义请求头值默认掩码显示，不把其明文写入日志、审计或 Web 控制台。
3. THE MCPProxy SHALL 在设置中提供监听端口编辑；保存前展示受影响的端点 URL 变化，并在保存失败时保留对话框内容与未保存状态。
4. WHEN 后端返回校验错误，THE MCPProxy SHALL 将字段级错误显示在对应输入项旁并汇总顶层错误；WHEN 表单存在未保存修改且用户尝试切换页面、关闭窗口或退出编辑，THE MCPProxy SHALL 提示确认。
5. THE MCPProxy SHALL 在删除服务器前要求确认，并在服务器表单中实时预览 `http://127.0.0.1:<当前端口>/<名称>/mcp` 且支持复制。
6. WHEN 保存成功，THE MCPProxy SHALL 以 REQ-3 的热应用规则刷新状态并关闭或更新编辑视图，同时在配置文件中保留 `${VAR}` 原文。

**Components Involved:** COMP-8, COMP-5, COMP-7

### REQ-14: 进程管理、优雅退出与平台抽象

**User Story:** As a 在本机运行多个 MCP 子进程的用户，I want 代理可靠地启动、监控和清理子进程，so that 不会遗留孤儿进程或让 stdout/stderr 阻塞影响协议通信。

**Acceptance Criteria:**

1. THE MCPProxy SHALL 直接以非 shell 方式启动 stdio 上游，参数按配置传递，子进程环境为当前进程环境与配置 `env` 合并（配置覆盖同名变量），工作目录使用 `cwd`（配置时）并 SHALL 在目录不存在时返回明确错误。
2. THE MCPProxy SHALL 持续读取并排空上游 stdout 与 stderr；stdout 仅按换行分隔 JSON-RPC 消息解析并写入环形日志缓冲；IF stdout 出现无法解析的消息，THEN THE MCPProxy SHALL 记录错误、使在飞请求失败并按崩溃路径重启实例。
3. THE MCPProxy SHALL 提供跨平台进程树终止适配：停止时先关闭子进程 stdin 并等待最多 5 秒，再终止整个进程树并等待最多 2 秒，仍存活则强制结束；Windows、Linux 与 macOS 分别使用平台适配实现，其他平台保持纯代码可编译的抽象边界。
4. WHEN 应用退出、服务器被禁用或删除、或监听端口切换需停止实例，所述终止流程 SHALL 被执行，不得遗留仍在运行的子进程。
5. THE MCPProxy SHALL 在以 Go 1.26 及以上工具链构建的 Windows 11 x64 上完成运行验收，并 SHALL 提供 Linux 与 macOS 的构建说明；代码中不得把 Windows 专属 API 泄漏到核心协议或 UI 绑定接口。

**Components Involved:** COMP-3, COMP-1, COMP-7, COMP-5

### REQ-15: 安全边界与本地访问保护

**User Story:** As a 只希望本机 Agent 访问代理的用户，I want 代理严格限制在本机回环地址并过滤恶意来源，so that 局域网或网页脚本无法借助本机代理调用 MCP 工具。

**Acceptance Criteria:**

1. THE MCPProxy SHALL 仅绑定 `127.0.0.1`，不提供关闭该绑定的配置项，不启用 TLS，不提供访问令牌认证。
2. THE MCPProxy SHALL 对所有代理 HTTP 请求执行 Host 与 Origin 校验（规则见 REQ-4），并 SHALL 不返回任何 `Access-Control-Allow-*` 响应头；IF 校验失败，THEN 返回 403。
3. THE MCPProxy SHALL 不通过 HTTP 暴露管理、配置、日志或审计接口；管理操作仅通过 Wails 进程内绑定与事件完成；未知路径 SHALL 返回 404。
4. THE MCPProxy SHALL 在配置校验中拒绝保留的协议请求头、非法名称、非 http/https 的上游 URL 以及越界端口，并 SHALL 将所有校验与运行错误中的密钥值排除。
5. THE MCPProxy SHALL 在 UI 中掩码敏感配置值，在审计中对敏感键名脱敏，并 SHALL 不把环境变量展开结果或上游配置密钥写入磁盘、日志与 Wails 事件。
6. THE MCPProxy SHALL 在请求体超过 4 MiB 时返回 413，并 SHALL 限制日志/审计的内存上限，避免恶意或异常输入造成无界内存增长。

**Components Involved:** COMP-2, COMP-5, COMP-6, COMP-8

## Non-Functional Requirements

### REQ-16: 性能与资源上限

**User Story:** As a 用代理降低多实例资源占用的用户，I want 代理自身开销可测且有界，so that 共享带来的额外成本低于重复启动上游的代价。

**Acceptance Criteria:**

1. 在 Windows 11 本机回环网络下，对小型非流式 JSON-RPC 请求，THE MCPProxy SHALL 使代理新增处理延迟的 p95 不超过 50 毫秒（不包含上游处理时间与客户端网络时间）。
2. THE MCPProxy SHALL 在收到上游流式事件或 SSE 消息时逐事件转发并及时刷新，不等待完整响应缓冲完成；`subscriptions/listen` 与长耗时工具调用 SHALL 可持续流式传输。
3. THE MCPProxy SHALL 在单个服务器上支持至少 32 个并发 Legacy 下游会话与 128 个在飞请求通过竞态检测测试，且进程数始终不超过一个。
4. THE MCPProxy SHALL 将日志、审计与参数摘要限制为固定容量与单条最大长度；在持续运行与环形覆盖场景下，这些缓冲区的内存占用有确定上界。
5. THE MCPProxy SHALL 以不超过 2 秒的周期采集 stdio 上游进程的 CPU 与内存指标，并以不超过 1 秒的批处理延迟推送日志与审计增量。

**Components Involved:** COMP-1, COMP-2, COMP-3, COMP-6

### REQ-17: 可靠性与恢复

**User Story:** As a 长时间让代理在后台常驻的用户，I want 异常退出后能自动恢复且不会放大副作用，so that 多会话共享在故障后仍然可预期。

**Acceptance Criteria:**

1. THE MCPProxy SHALL 通过单飞启动、每实例单一所有权与同步映射保证无数据竞争；核心包 SHALL 在 `go test -race` 下通过协议与并发测试。
2. WHEN 上游崩溃或上游 HTTP 会话丢失，THE MCPProxy SHALL 立即让在飞请求以明确错误结束、绝不自动重发已发送的非幂等请求，并按 REQ-5 的退避策略恢复实例。
3. THE MCPProxy SHALL 在配置写入时使用临时文件加原子替换，IF 写入失败，THEN 旧配置文件保持完整；THE MCPProxy SHALL 在运行时配置校验失败时保持全部旧状态不变。
4. WHEN 实例处于启动失败、握手失败或崩溃循环时，THE MCPProxy SHALL 在状态中保留最近错误与重启次数供 UI 展示，并 SHALL 继续遵循退避策略直到手动停止或应用退出。
5. WHEN 应用正常退出，THE MCPProxy SHALL 在合理宽限期内终止全部上游子进程并释放监听端口；再次启动不得因单实例锁或遗留资源失败。

**Components Involved:** COMP-1, COMP-3, COMP-4, COMP-5, COMP-7

### REQ-18: 兼容性与依赖约束

**User Story:** As a 维护该桌面应用的用户，I want 技术栈与依赖范围被明确约束，so that 实现不会偏离已确认的协议与平台边界。

**Acceptance Criteria:**

1. THE MCPProxy SHALL 使用 Go 1.26 及以上工具链、Wails v3.1.0（`github.com/wailsapp/wails/v3`）、官方 Go MCP SDK（`github.com/modelcontextprotocol/go-sdk` v1.9.x）、gopsutil v4、Vue 3 + TypeScript + Vite 与 Naive UI；未经用户确认不得新增其他第三方依赖。
2. THE MCPProxy SHALL 不引入无头 CLI 运行模式、HTTP 管理 API、HTTP+SSE 下游或上游、Legacy 与 Modern 互译、`mcpServers` 格式导入、持久化监控历史或图表、多实例进程池、按工具过滤/聚合及 OAuth 交互流程。
3. THE MCPProxy SHALL 在 Windows 11 x64 上通过构建与验收，并 SHALL 在 Linux 与 macOS 上保持核心包与协议包可编译的跨平台抽象及文档化构建步骤（不纳入首版运行验收）。
4. THE MCPProxy SHALL 仅使用已确认的 Wails、MCP SDK 与 gopsutil 版本系列，并在实现中记录锁定的具体版本于 `go.mod` 与前端依赖清单。

**Components Involved:** COMP-1, COMP-5, COMP-7, COMP-8

### REQ-19: 可维护性与测试验证

**User Story:** As a 后续维护该代理的开发者，I want 核心逻辑与传输层可独立测试并具备自动化验证矩阵，so that 协议细节与并发行为可以被持续验证。

**Acceptance Criteria:**

1. THE MCPProxy SHALL 将配置、协议、上游管理、HTTP 处理、遥测与 Wails 外壳拆分在互不循环依赖的 Go 包中，核心包不得导入 Wails 或前端代码。
2. THE MCPProxy SHALL 提供单元测试覆盖配置校验、环境变量展开、版本与时代分类、初始化缓存改写、请求与进度标识重映射、订阅与日志过滤、敏感信息脱敏、环形缓冲与退避逻辑。
3. THE MCPProxy SHALL 使用官方 Go SDK 构建 Legacy 与 Modern 的 stdio 与 HTTP 测试夹具服务器，自动化验证发送、流式通知、取消、订阅、上游主动请求、崩溃恢复与 HTTP 404 会话丢失场景。
4. THE MCPProxy SHALL 提供端到端测试验证并发多个下游连接同一服务器时仅存在一个上游进程，且首次初始化只发生一次；测试 SHALL 可在不启动 Wails 窗口的情况下实例化核心代理。
5. THE MCPProxy SHALL 在提交实现前通过 `go vet ./...`、`go test -race ./...`、前端类型检查与构建以及 Windows 11 桌面端手工验收清单。

**Components Involved:** COMP-1, COMP-2, COMP-3, COMP-4, COMP-5, COMP-6, COMP-7, COMP-8

### REQ-20: 用户与构建文档

**User Story:** As a 安装或修改该项目的用户，I want 获得准确的构建、运行与配置说明，so that 我能复现构建并正确配置客户端入口。

**Acceptance Criteria:**

1. THE MCPProxy 实现 SHALL 在仓库中提供 `README.md`，至少覆盖工具链先决条件（Go 1.26+、Wails v3 CLI、Node.js、Windows WebView2）、Windows 构建与打包命令、Linux 与 macOS 构建说明、配置 schema 与完整示例、端点使用方式、${VAR} 用法、协议行为与已知限制。
2. THE README SHALL 明确列出 Wails 工具链与 Go 版本要求，并说明当前环境若版本不足需先升级；命令与参数 SHALL 与最终实现一致。
3. THE README SHALL 说明默认配置目录、`--config`、托盘与开机自启行为、审计不落盘与敏感字段脱敏策略，以及单实例与优雅退出行为。

**Components Involved:** COMP-5, COMP-7, COMP-1

## Constraints and Boundaries

### Technical Constraints

- 语言与工具链：Go 1.26+、Wails v3.1.0、Node.js、Vue 3 + TypeScript + Vite、Naive UI；Go 依赖限定为 Wails、官方 Go MCP SDK v1.9.x、gopsutil v4 及其既有传递依赖。
- 协议：MCP Legacy 2025-era（Streamable HTTP 2025-03-26/06-18/11-25）与 Modern 2026-07-28；仅 Streamable HTTP 下游与上游；同一上游实例只能处于一个协议时代。
- 平台：Windows 11 x64 为首版验收平台；Wails 桌面应用，无头与服务器化部署不在首版范围。
- 安全：仅回环地址、无鉴权、严格 Host/Origin 校验、请求体 4 MiB 上限；管理仅通过 Wails 绑定。

### Scope Boundaries

- **In Scope：** 桌面应用与托盘；JSON 配置与 UI 管理；双时代下游 Streamable HTTP 端点；stdio 与 HTTP 上游单实例共享；懒启动、常驻与崩溃重启；Legacy 语义化初始化缓存与下游会话；消息级透明中转；上游主动请求唯一在飞策略；内存监控、日志与请求审计；Windows 11 验收与跨平台抽象/构建说明。
- **Out of Scope：** 远程/局域网监听、鉴权、TLS、HTTP 管理 API；下游或上游 HTTP+SSE（2024-11-05）；Legacy 与 Modern 跨时代翻译；`mcpServers` 配置导入；无头 CLI 模式；持久化历史指标或图表；每服务器多进程池；MCP 工具聚合、重命名、权限过滤与提示词改写；OAuth 交互登录；Linux/macOS 首版运行验收。
- **Deferred：** 上述 Out of Scope 能力如需引入，必须重新经过需求确认与设计评审，不在本次规划内预留隐藏开关或字段。

### Assumptions

- 用户本机已安装可用的 MCP stdio 服务器运行环境（如 Node.js、uv 或本地可执行文件），MCPProxy 只负责按配置启动并管理进程，不负责安装上游服务器。
- 上游服务器遵循其声明协议版本的基本行为；对于自身违反 MCP 规范的服务器，MCPProxy 记录错误并返回可诊断错误，不做兼容性猜测。
- 目标 Agent 客户端支持 Streamable HTTP；Legacy 客户端支持基于 `initialize` 的 2025-era 版本，Modern 客户端遵循 2026-07-28 的请求头与 `_meta` 约定。
