# MCPProxy

MCPProxy 是一个运行在本机 Windows 桌面环境的 MCP（Model Context Protocol）代理与上游进程共享工具：多个 Agent / MCP 客户端连接同一个通用 MCP 服务器时，代理只保留一个上游实例（一个 `stdio` 子进程或一个受管 HTTP 逻辑会话），通过 `http://127.0.0.1:<port>/<mcpname>/mcp` 提供统一的 Streamable HTTP 双时代入口。

- 核心代理：Go 1.26+
- 桌面外壳：Wails v3.1.0（主窗口 + 系统托盘 + 单实例 + 开机自启）
- 管理界面：Vue 3 + TypeScript + Vite + Naive UI（中文界面，深色主题）
- 协议：Legacy `2025-03-26` / `2025-06-18` / `2025-11-25` 与 Modern `2026-07-28`
- 传输：下游仅 Streamable HTTP；上游支持 `stdio` 与 Streamable HTTP

需求、设计与任务基线见 `docs/requirements.md`、`docs/design.md`、`docs/tasks.md`。

---

## 安装

### 从 GitHub Releases 安装（推荐）

适用于 **Windows 11 x64**。在 [Releases](https://github.com/CloudSwordSage/MCPProxy/releases) 页面下载对应版本的 Windows 产物：

| 文件 | 说明 |
|---|---|
| `MCPProxy-v<版本>-windows-amd64-installer.exe` | NSIS 安装程序，按向导安装并创建开始菜单与桌面快捷方式；缺少 WebView2 Runtime 时会自动检测并安装。 |
| `MCPProxy-v<版本>-windows-amd64.exe` | 免安装便携版，下载后直接运行。 |
| `MCPProxy-v<版本>-SHA256SUMS.txt` | 上述文件的 SHA-256 校验值。 |

当前版本 **v0.1.0**：[下载页](https://github.com/CloudSwordSage/MCPProxy/releases/tag/v0.1.0)。

- **系统要求**：Windows 11 x64；WebView2 Runtime（Windows 11 通常已内置；便携版运行前请确认已安装 Microsoft Edge WebView2 Runtime）。首次启动需要可用的 MCP stdio 服务器运行环境（如 Node.js、`uv` 或本地可执行文件），MCPProxy 只负责按配置启动和管理上游进程。
- **安装程序**：默认按机器范围安装（需要管理员权限），安装到系统 `Program Files\MCPProxy\MCPProxy`，可执行文件名为 `MCPProxy.exe`。按向导完成安装后，通过开始菜单或桌面快捷方式启动。
- **便携版**：将下载的 `MCPProxy-v0.1.0-windows-amd64.exe` 放到任意目录后双击运行即可，无需安装；也可以重命名为 `mcpproxy.exe` 后配合命令行参数使用。
- **首次启动**：默认打开中文管理窗口，并自动创建 `%AppData%\MCPProxy\config.json`（默认监听端口 `8765`）；关闭窗口后程序驻留系统托盘并继续提供代理服务。
- **升级或卸载**：安装版通过“设置 > 应用”卸载或在开始菜单卸载；便携版直接替换可执行文件；开机自启可在设置页或托盘菜单中随时关闭（对应当前用户 `HKCU\Software\Microsoft\Windows\CurrentVersion\Run` 注册项）。

```powershell
# 在下载目录核对 SHA-256（与 SHA256SUMS.txt 中的值比较）
Get-FileHash -Algorithm SHA256 .\MCPProxy-v0.1.0-windows-amd64.exe
Get-FileHash -Algorithm SHA256 .\MCPProxy-v0.1.0-windows-amd64-installer.exe

# 运行安装程序
.\MCPProxy-v0.1.0-windows-amd64-installer.exe

# 或直接运行便携版（支持 --hidden 与 --config 参数）
.\MCPProxy-v0.1.0-windows-amd64.exe
.\MCPProxy-v0.1.0-windows-amd64.exe --hidden
.\MCPProxy-v0.1.0-windows-amd64.exe --config E:\path\to\config.json
```

### 从源码构建与安装

先按下文“工具链与先决条件”准备 Go 1.26+、Wails CLI v3.1.0、Node.js 20+ 与 WebView2 Runtime，然后在仓库根目录执行：

```powershell
# 首次检出或 Wails 子模块更新后：初始化子模块并应用本地托盘定位补丁
git submodule update --init --recursive
git -C third_party/wails apply --directory=v3 ../../patches/wails-v3.1.0-tray-menu-anchor.patch

go mod download
cd frontend; npm install; cd ..

# 仅构建：生成前端并编译便携可执行文件 bin\mcpproxy.exe
wails3 build

# 打包：额外生成 NSIS 安装包 bin\MCPProxy-amd64-installer.exe（需要 NSIS/makensis）
wails3 package
```

`go.mod` 通过 `replace github.com/wailsapp/wails/v3 => ./third_party/wails/v3` 使用子模块中的 Wails v3.1.0 源码；上述补丁修复第三方托盘宿主（MyDockFinder、yasb 等）接管托盘图标时的菜单定位，必须在 `go test`、`go vet` 与 `wails3 build/package` 之前应用。补丁内容、幂等校验与 Wails 升级/移除方法见 `patches/README.md`。未初始化子模块时 Go 构建会直接失败；未应用补丁时构建产物仍使用上游托盘定位逻辑。

构建完成后可直接运行 `.\bin\mcpproxy.exe`，或运行生成的 `bin\MCPProxy-amd64-installer.exe` 按向导安装。Linux 与 macOS 的构建方式见下文。

---

## 功能概览

- **每服务器单上游实例**：首个需要该服务器的请求懒启动上游；并发首个请求合并为一次启动与握手；实例常驻直到手动停止、禁用、删除或应用退出。
- **消息级透明中转**：按原始 JSON-RPC 方法、参数、结果与错误转发（包括未知/扩展方法），保留上游错误码、消息与 `error.data`；全局重映射请求 ID、进度令牌与订阅流 ID。
- **Legacy 初始化语义缓存**：上游只发送一次 `initialize` 与 `notifications/initialized`；每个下游 `initialize` 由代理按协商版本改写 `protocolVersion` 应答。
- **双时代直通**：同一个 `/<mcpname>/mcp` 端点同时识别 Legacy 与 Modern 客户端；每个上游按 `protocol` 锁定一个时代；不做跨时代翻译。
- **会话与通知路由**：Legacy 下游会话使用密码学随机 `Mcp-Session-Id`，支持独立 GET SSE 通知流与 `DELETE` 终止；资源订阅引用计数、日志级别聚合与过滤、列表变更广播、上游主动请求唯一在飞策略。
- **故障恢复**：上游崩溃、stdout 非法 JSON、Legacy HTTP 上游 404 会话丢失后在飞请求以明确错误结束且不自动重试；按指数退避自动重启（默认 1s 起、倍率 2、上限 30s，稳定 60s 重置），并比较能力指纹决定保留或关闭旧下游会话。
- **可观测但不落盘**：每服务器内存环形缓冲保留最近日志与请求审计各 200 条，敏感键递归脱敏、日志与摘要截断；CPU/内存来自 gopsutil，HTTP 上游显示 N/A。
- **安全边界**：仅监听 `127.0.0.1`、无 TLS/无鉴权、严格 Host/Origin 校验、无 CORS 响应头、4 MiB 请求体上限、请求体批量数组拒绝、管理操作仅经 Wails 进程内绑定。
- **桌面体验**：默认显示主窗口；`--hidden` 仅驻留托盘；关闭窗口隐藏到托盘并继续代理；单实例锁（二次启动唤起已有主窗口后退出）；托盘菜单可启停/重启服务器、切换开机自启与退出；退出时优雅终止全部上游子进程。

---

## 工具链与先决条件

| 工具 | 要求 | 说明 |
|---|---|---|
| Go | **1.26 及以上** | `go.mod` 为 `go 1.26.0`；本仓库验证使用 `go1.26.10`。若本机 `go version` 低于 1.26，可执行 `go env -w GOTOOLCHAIN=go1.26.10`（或 `GOTOOLCHAIN=auto` + `go mod` 自动下载工具链）。 |
| Wails CLI v3 | **v3.1.0** | 与库 `github.com/wailsapp/wails/v3 v3.1.0` 配套；库源码由 `go.mod` 的 `replace` 指向子模块 `third_party/wails/v3`，需初始化子模块并应用 `patches/wails-v3.1.0-tray-menu-anchor.patch`（见 `patches/README.md`）。安装：`go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0`；升级后确认 `wails3 version` 输出 `v3.1.0`。 |
| Node.js / npm | Node.js 20+（验证使用 v26.9.0 / npm 12.2.1） | 构建前端与生成绑定。 |
| WebView2 Runtime | Windows 11 通常内置 | Windows 运行桌面窗口必需；缺少时安装 Microsoft Edge WebView2 Runtime。 |
| NSIS（可选） | 仅 `wails3 package` 生成安装包时需要 | 不生成安装包可只运行 `wails3 build`。 |

本机需具备可访问 Go 模块代理与 npm registry 的网络环境。首次构建前可执行：

```powershell
go version
wails3 version
node --version
npm --version
wails3 doctor
```

核心逻辑与协议测试不依赖 WebView / 桌面窗口，可在无 GUI 环境运行。

---

## 构建、运行与打包

### Windows 11（首版验收平台）

```powershell
# 安装 Go 与前端依赖（如尚未执行）
go mod download
cd frontend; npm install; cd ..

# 生成 TypeScript 绑定（wails3 build 会自动执行）
wails3 generate bindings -ts -i -d frontend/bindings -clean=true

# 仅构建（自动生成绑定、构建前端并嵌入二进制）
wails3 build
# 产物：bin\mcpproxy.exe

# 运行
.\bin\mcpproxy.exe
.\bin\mcpproxy.exe --hidden
.\bin\mcpproxy.exe --config E:\path\to\config.json
.\bin\mcpproxy.exe --config E:\path\to\config.json --hidden

# 开发模式（Vite 热更新 + Wails）
wails3 dev

# 生成安装包（可选；默认 NSIS，需要 makensis / Wails 打包工具链）
wails3 package
```

说明：

- `wails3 build` 依次执行 `go mod tidy`、图标生成、npm 依赖安装、TypeScript 绑定生成、前端类型检查与 Vite 生产构建，最后编译出 `bin\mcpproxy.exe`。
- `go.mod` 的 `replace` 指向子模块 `third_party/wails/v3`，构建前需完成子模块初始化并应用本地 Wails 补丁；补丁应用方式与幂等校验见 `patches/README.md`。
- 前端也可单独执行 `cd frontend; npm run build`（等价于 `vue-tsc && vite build --mode production`）。
- `bin\`、`frontend\dist\`、`frontend\node_modules\` 等已在 `.gitignore` 中忽略。

### Linux 与 macOS（跨平台构建说明）

首版仅 Windows 11 纳入运行验收；核心包（`internal/config`、`protocol`、`proxy`、`upstream`、`telemetry`、`app`、`redact`）保持跨平台抽象并通过 `GOOS=linux` / `GOOS=darwin` 交叉编译检查。

跨平台构建前同样需要初始化子模块并应用 Wails 补丁：

```bash
git submodule update --init --recursive
git -C third_party/wails apply --directory=v3 ../../patches/wails-v3.1.0-tray-menu-anchor.patch
```

- **Linux**：安装 Go 1.26+、Wails v3 CLI、Node.js，以及 Wails/WebKitGTK 所需的系统开发库（GTK3/GTK4、WebKitGTK、`pkg-config` 等，具体按 Wails v3 官方文档 `wails3 doctor` 提示安装）。随后在仓库根目录执行 `wails3 build`，产物位于 `bin/mcpproxy`。进程树终止使用 POSIX 进程组（`SIGTERM` / `SIGKILL`）；开机自启通过 XDG autostart `.desktop` 项实现；配置目录为 `$XDG_CONFIG_HOME/MCPProxy/config.json`（默认 `~/.config/MCPProxy/config.json`）。
- **macOS**：安装 Xcode Command Line Tools、Go 1.26+、Wails v3 CLI、Node.js 后执行 `wails3 build`。开机自启使用 Wails Autostart（SMAppService 或 LaunchAgent）；配置目录为 `~/Library/Application Support/MCPProxy/config.json`；进程树终止使用 POSIX 进程组。
- 只验证核心包可编译：

```bash
GOOS=linux go build ./internal/config ./internal/protocol ./internal/proxy ./internal/upstream ./internal/telemetry ./internal/app ./internal/redact
GOOS=darwin go build ./internal/config ./internal/protocol ./internal/proxy ./internal/upstream ./internal/telemetry ./internal/app ./internal/redact
```

---

## 配置

### 配置文件位置

| 平台 | 默认路径 |
|---|---|
| Windows | `%AppData%\MCPProxy\config.json`（由 `os.UserConfigDir()` 推导） |
| Linux | `$XDG_CONFIG_HOME/MCPProxy/config.json` 或 `~/.config/MCPProxy/config.json` |
| macOS | `~/Library/Application Support/MCPProxy/config.json` |

- `--config <path>`（或 `--config=<path>`）覆盖默认路径；`--hidden` 仅隐藏初始主窗口（自启场景使用）。
- 首次启动且目标文件不存在时自动创建目录并生成默认配置：`{"listen":{"port":8765},"servers":{}}`。
- 代理不监听外部文件改动；仅在应用启动时读取配置，以及 UI 保存时写入并热应用。外部手工修改文件需重启应用生效。

### Schema 示例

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

### 字段说明

| 字段 | 类型 | 默认值 | 约束与语义 |
|---|---|---|---|
| `listen.port` | integer | `8765` | 1–65535；监听地址固定 `127.0.0.1`，无 host 字段。 |
| `defaults.startTimeoutMs` | integer | `30000` | > 0；启动连接器/子进程预算。 |
| `defaults.handshakeTimeoutMs` | integer | `30000` | > 0；探测与初始化总预算。 |
| `defaults.requestTimeoutMs` | integer | `0` | 0 表示不限制；> 0 时限制普通转发请求（Legacy GET SSE 与 Modern `subscriptions/listen` 不受限制）。 |
| `defaults.restart.initialDelayMs` | integer | `1000` | > 0；首次崩溃重启延迟。 |
| `defaults.restart.multiplier` | number | `2` | ≥ 1；退避倍率。 |
| `defaults.restart.maxDelayMs` | integer | `30000` | ≥ `initialDelayMs`；退避上限。 |
| `defaults.restart.stableResetMs` | integer | `60000` | > 0；稳定运行达到该时长后重置退避。 |
| `servers.<name>` | object | `{}` | 名称必须匹配 `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`。 |
| `transport` | string | 必填 | `stdio` 或 `http`。 |
| `protocol` | string | `auto` | `auto`、`2026-07-28`、`2025-11-25`、`2025-06-18`、`2025-03-26`；`2024-11-05` 被拒绝。 |
| `disabled` | boolean | `false` | 禁用后不启动、不暴露路由，既有实例与会话停止。 |
| `command` | string | stdio 必填 | 直接以非 shell 方式启动；不拆分、不通配展开。 |
| `args` | string[] | `[]` | 逐项传递。 |
| `env` | object(string→string) | `{}` | 与父进程环境合并，同名覆盖（Windows 键名不区分大小写）；值支持 `${VAR}`。 |
| `cwd` | string | 空 | 工作目录；配置时必须存在且为目录。 |
| `url` | string | http 必填 | 仅 `http` / `https` 绝对 URL；支持 `${VAR}`。 |
| `headers` | object(string→string) | `{}` | 附加到每次上游请求；键不得为协议保留头；值支持 `${VAR}`。 |
| 每服务器 `startTimeoutMs` / `handshakeTimeoutMs` / `requestTimeoutMs` / `restart` | 同 defaults | 继承 `defaults` | 留空继承；`requestTimeoutMs: 0` 可显式表示不限制；`restart` 可只覆写部分字段。 |

严格校验规则：

- 拒绝未知字段、重复 JSON 键、类型不符、跨传输字段（stdio 配 `url`/`headers`；http 配 `command`/`args`/`env`/`cwd`）。
- 保留请求头（不区分大小写，任何 `mcp-` 前缀均保留）：`host`、`content-type`、`accept`、`content-length`、`transfer-encoding`、`connection`、`mcp-protocol-version`、`mcp-session-id`，以及所有 `Mcp-*` 请求头。
- 错误以带字段路径的列表返回（如 `servers.filesystem.env.API_TOKEN`、`listen.port`），字段错误展示在表单对应输入项旁并汇总。
- 配置保存使用同目录临时文件 + 同步 + 原子替换；写入失败不破坏旧文件；验证失败不修改文件、不改变监听与运行中的实例。

### `${VAR}` 环境变量展开

- 语法：`${` + `[A-Za-z_][A-Za-z0-9_]*` + `}`；支持整段值或嵌入字符串替换；不支持默认值、转义或嵌套。
- 作用范围：`command`、`args` 各元素、`env` 各值、`cwd`、`url`、`headers` 各值；不展开服务器名、映射键与 JSON 键。
- 引用的变量缺失或语法非法时校验失败，错误只包含字段路径与变量名，不包含其它密钥值。
- 配置文件与保存操作保留 `${VAR}` 模板原文；展开结果仅存在运行时内存。
- UI 中 `env` / `headers` 的值默认掩码显示（可点击显示），日志、审计、Wails 事件与错误消息不输出展开后的密钥值。

### 保存与热应用规则

1. 全量校验、环境变量展开校验、保留头校验、端口范围与名称校验；失败时保留旧配置、旧文件与运行中实例。
2. 监听端口变化时先尝试绑定新端口；绑定失败直接返回错误且不改文件；绑定成功后再原子写入配置并切换监听。
3. 新增或由禁用转启用的服务器保持懒启动（首次请求才启动）。
4. 运行中被修改的服务器立即重启（重置退避）；未运行的被修改服务器采用新配置并保持未启动。
5. 被删除或被禁用的服务器立即停止、终止子进程/上游流并从路由移除，其既有下游会话失效（后续请求 404）。
6. 监听端口切换成功后关闭全部下游 HTTP 会话与旧连接并保持上游实例运行，客户端需使用新端口重新连接。
7. 保存与热应用完成后发送 `config:applied` 事件，Web UI 重新拉取完整快照。

---

## 下游端点使用

每个已启用服务器暴露：

```text
http://127.0.0.1:<port>/<mcpname>/mcp
```

- 未知、名称非法或被禁用的服务器名返回 `404`；其他路径（包括 `/`）均返回 `404`，代理不提供管理 HTTP 接口。
- `Host` 仅允许 `127.0.0.1:<port>` 或 `localhost:<port>`；存在 `Origin` 时仅允许 `http://127.0.0.1:<port>` 或 `http://localhost:<port>`；否则返回 `403`，且不返回任何 `Access-Control-Allow-*` 响应头。
- 请求体上限 4 MiB（超出 `413`）；`POST` 仅接受 `Content-Type: application/json`（否则 `415`）；批量 JSON-RPC 数组返回 `400`（`-32600`）。
- Legacy `POST` 响应使用 `text/event-stream`（`initialize` 为 `application/json`）；要求 `Accept` 同时包含 `application/json` 与 `text/event-stream`（否则 `406`）。

### Legacy 2025-era（`2025-03-26` / `2025-06-18` / `2025-11-25`）

| 请求 | 行为 |
|---|---|
| `POST` + `initialize` | 触发/复用上游握手；返回改写 `protocolVersion` 的 `InitializeResult`（`application/json`）与 `Mcp-Session-Id` 响应头。 |
| `POST` + `notifications/initialized` | 要求有效会话；返回 `202` 并吞掉通知（不向上游转发）。 |
| `POST` + 请求/通知/客户端响应 | 要求 `Mcp-Session-Id`（缺失 `400`、未知/已关闭 `404`）；`MCP-Protocol-Version` 缺失按会话版本，出现但不等于会话版本返回 `400`；请求返回 SSE 响应流并在最终响应后关闭；通知与客户端响应返回 `202`；`notifications/cancelled` 映射为上游请求 ID。 |
| `GET` | 要求有效会话与 `Accept: text/event-stream`；建立该会话独立 SSE 通知流（新流替换旧流）。 |
| `DELETE` | 要求有效会话；仅关闭该下游会话与其流、取消会话在飞请求，返回 `204`，不影响上游实例与其他会话。 |

- 代理拦截 Legacy `resources/subscribe`、`resources/unsubscribe`：按 URI 维护跨会话引用计数，仅在计数 `0→1` / `1→0` 时向上游发送内部请求并返回上游结果，其余本地成功；失败不更新状态并返回上游错误。
- 代理拦截 Legacy `logging/setLevel`：记录每会话阈值，按最宽松阈值聚合；仅聚合变化时向上游发送一次 `logging/setLevel`。`notifications/message` 按每会话阈值过滤；未设置阈值的会话接收上游发出的全部日志。
- `notifications/resources/updated` 仅发送给订阅对应 URI 的会话；列表变更与其他未识别通知广播给全部活动会话（写入其独立 GET SSE 流；无独立流则丢弃并记录调试日志）。`notifications/progress` 优先写入所属请求的 POST SSE 流，否则回退到会话独立流。
- 上游 Legacy 主动请求（`sampling/createMessage`、`roots/list`、`elicitation/create`）：仅当该实例当前恰好有一个在飞下游请求且该客户端声明了对应能力时，通过该请求的 POST 流（或会话独立流）转发；否则立即向上游返回 `NO_UNIQUE_CLIENT`（`-32053`），不排队、不打断现有请求。
- Legacy 下游的 `notifications/roots/list_changed` 会被丢弃并记录调试日志。
- Legacy POST 连接断开不视为取消；会话 `DELETE`、会话关闭、超时与应用退出会取消相关上游请求。

### Modern（`2026-07-28`）

- 仅支持 `POST`；`GET` / `DELETE` 返回 `405` 且 `Allow: POST`。
- 请求体 `params._meta["io.modelcontextprotocol/protocolVersion"]` 存在，或 `MCP-Protocol-Version` 头为 `2026-07-28`（或更高日期版本）时归类为 Modern 请求。
- 校验规则：`MCP-Protocol-Version` 必须存在并等于 `_meta` 中的版本；`Mcp-Method` 必须存在并等于请求方法；`tools/call`、`resources/read`、`prompts/get` 必须包含 `Mcp-Name` 并与参数中的 `name`/`uri` 一致（支持 `=?base64?...?=` 哨兵解码比较）；所有 `Mcp-*` 协议头（含 `Mcp-Param-*`）透传给 HTTP 上游。头部缺失/不匹配返回 `400`（`-32020 HeaderMismatch`）；`_meta` 缺失或非法返回 `400`（`-32602`）。
- 协议版本不是 `2026-07-28` 时返回 `400` + `-32022 UnsupportedProtocolVersionError`，`data: {"supported":["2026-07-28"],"requested":"<请求版本>"}`。
- Modern 客户端不得在 `POST` 中发送 JSON-RPC 响应（返回 `400`）。
- `subscriptions/listen` 作为普通 `POST` 请求转发：SSE 长流保持打开，事件逐条 `flush` 透传；下游关闭响应流时取消对应上游请求。
- 上游为 HTTP 时按其响应 `Content-Type` 透传 JSON（`application/json`）或 SSE（`text/event-stream`）；上游为 stdio 时以 SSE 返回并在最终响应后结束 `subscriptions/listen` 之外请求的流。

### 时代匹配与 `protocol` 配置

| 场景 | 行为 |
|---|---|
| `protocol: "auto"` | 首次启动先发送 `server/discover` 探测（预算 `min(3s, handshakeTimeoutMs/3)`）；支持 `2026-07-28` 则锁定 Modern 并缓存结果；否则回退 Legacy `initialize`（默认请求 `2025-11-25`，取上游响应版本）。 |
| `protocol: "2026-07-28"` | 直接发送 `server/discover` 校验；不支持则启动失败。 |
| `protocol: "2025-11-25"` / `"2025-06-18"` / `"2025-03-26"` | 跳过 Modern 探测，直接以该版本发送 Legacy `initialize`，以上游响应 `protocolVersion` 为协商结果。 |
| Legacy 下游访问锁定 Modern 的上游 | 返回 JSON-RPC 错误 `PROTOCOL_MISMATCH`（`-32050`），`data.supported` 列出当前可用版本与 `data.requested`。 |
| Modern 客户端访问锁定 Legacy 的上游 | 返回 HTTP `400` + `text/plain` 说明（非可识别的 Modern JSON-RPC 错误体），双时代客户端据此回退到 Legacy `initialize`；需要服务 Legacy 下游时请将 `protocol` 显式锁定为某个 Legacy 版本。 |
| 跨时代翻译 | 不支持。 |

### 上游连接行为

- **stdio**：每条 JSON-RPC 消息压缩为单行 UTF-8 JSON + LF；stdout 单行上限 16 MiB；stderr 按行采集为日志；非 JSON stdout 行触发协议错误，使在飞请求以 `UPSTREAM_PROTOCOL_ERROR` 失败并按崩溃路径重启。
- **Streamable HTTP**：配置 `headers` 附加到每次请求；Legacy 保存 `Mcp-Session-Id` 与协商版本，后续请求携带该会话标识与 `MCP-Protocol-Version`，并尝试建立 GET SSE 流（`405` 时继续仅用 POST，不支持的独立流不会导致实例失败；断开后约 1s 重连且不发送 `Last-Event-ID`）；会话丢失（`404`）使触发请求以 `UPSTREAM_SESSION_LOST` 失败且不重试，随后按退避重新初始化。Modern 逐请求无状态 POST 上游。
- 关闭或重启 HTTP 上游实例时尽力发送 Legacy 会话 `DELETE` 并关闭未完成响应流。

### 代理错误码

| JSON-RPC 错误码 | `data.proxyCode` | 含义 |
|---|---|---|
| `-32022` | —（`data.supported` / `data.requested`） | `UnsupportedProtocolVersionError`（Modern 版本不受支持） |
| `-32050` | `PROTOCOL_MISMATCH` | 无共同协议时代/版本（`data.supported` 列出可用版本） |
| `-32051` | `UPSTREAM_UNAVAILABLE` | 上游不可用、已退出或等待就绪超时 |
| `-32052` | `UPSTREAM_HANDSHAKE_FAILED` | 启动或握手失败/超时 |
| `-32053` | `NO_UNIQUE_CLIENT` | 无唯一可承接的上游主动请求客户端，或客户端缺少对应能力 |
| `-32054` | `REQUEST_TIMEOUT` | 请求超过每服务器 `requestTimeoutMs` |
| `-32055` | `UPSTREAM_SESSION_LOST` | Legacy HTTP 上游会话丢失（404） |
| `-32056` | `INSTANCE_STOPPED` | 实例被手动停止 |
| `-32057` | `UPSTREAM_PROTOCOL_ERROR` | 上游协议错误（stdout 非法 JSON、异常响应帧等） |

上游业务错误（`code`/`message`/`data`）原样透传，不重新编号。

### 客户端配置示例

许多支持 Streamable HTTP 的 MCP 客户端使用类似配置（字段名以客户端实际格式为准）：

```json
{
  "mcpServers": {
    "filesystem": {
      "type": "http",
      "url": "http://127.0.0.1:8765/filesystem/mcp"
    }
  }
}
```

---

## 桌面行为：主窗口、托盘、自启与退出

- **主窗口**：正常启动显示主窗口；`--hidden` 启动仅驻留托盘。关闭按钮将窗口隐藏到系统托盘，代理与上游实例继续运行；窗口重新显示或获得焦点时重新拉取完整快照。
- **单实例**：使用唯一 ID `com.mcpproxy.app`。已有实例运行时再次启动不会启动第二个代理或监听端口，而是唤起已有主窗口后退出新进程。
- **托盘菜单**：
  - 打开主界面
  - 按服务器列出状态子菜单：状态、启动、停止、重启（依据当前状态与禁用状态启用/禁用）
  - 开机自启开关
  - 退出
- **开机自启**：默认关闭。开启时调用平台原生登录启动机制（Windows 为 `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`，注册表值名 `com.mcpproxy.app`），启动参数为 `--hidden`；若应用以 `--config <path>` 启动，则同时保留 `--config <path>`。关闭时移除注册项并同步托盘与设置页状态。
- **退出**：仅托盘菜单的“退出”会终止应用。退出流程停止接受新连接并关闭监听、关闭全部下游会话/流、为 Legacy 在飞请求尽力发送取消、并行停止全部上游实例：Legacy HTTP 上游尽力发送 `DELETE`；stdio 子进程先关闭 stdin 等待最多 5 秒，再终止整个进程树（Windows Job Object / Unix 进程组 `SIGTERM`）等待最多 2 秒，仍存活则强制结束。单实例锁随进程退出释放，再次启动可正常绑定端口。

### CLI 参数

| 参数 | 说明 |
|---|---|
| `--config <path>` / `--config=<path>` | 使用指定的配置文件路径（自启开启时一并保留）。 |
| `--hidden` | 初始不显示主窗口，仅驻留系统托盘（开机自启使用）。 |

---

## 日志、请求审计与脱敏

- 界面日志与请求审计仅在内存中保存，不落盘、不跨重启保留；不提供持久化历史指标或图表。
- 进程级诊断日志写入 `%AppData%\MCPProxy\logs\diagnostics.log`（超过 4 MiB 时轮转为 `diagnostics.log.old`），只记录启动/退出、Wails 与 WebView2 错误和 Go 运行时 panic，不包含界面日志或审计条目。
- 每个服务器保留最近 **200 条日志** 与 **200 条请求审计**，满时环形覆盖最旧记录。
- 日志单行截断至 **2048 字节**（UTF-8 安全）；审计参数摘要截断至 **512 字符**。
- 键名（不区分大小写）包含 `token`、`secret`、`password`、`passwd`、`authorization`、`cookie`、`api_key`、`apikey`、`credential` 的递归值替换为 `[REDACTED]`；日志文本中的 `key=value` / `key: value` 形式敏感键值同样脱敏。展开后的 `${VAR}` 密钥值会在日志与错误消息中替换为 `[REDACTED]`。
- 请求审计默认开启；可在“日志与审计”页右上角开关或“设置”页全局关闭；关闭后不再新增审计记录。
- 可按服务器或全部清除日志与审计；清除不影响运行中的实例、上游进程或待处理请求。
- 日志/审计增量以约 100ms 批量事件推送（每批最多 50 条），慢消费者导致队列满时丢弃最旧并计数，不阻塞协议路径。
- 界面中可按服务器筛选，点击审计记录查看完整错误码与脱敏后的参数摘要详情。

### Wails 事件

| 事件 | 负载 |
|---|---|
| `instance:state` | `InstanceSnapshot`（实例状态变化即时推送） |
| `metrics:tick` | `InstanceSnapshot[]`（约每 1 秒指标与计数快照） |
| `logs:append` | `{server, entries}`（批量日志增量） |
| `audit:append` | `{server, entries}`（批量审计增量） |
| `config:applied` | `{listenPort, serverNames}` |
| `app:error` | `{message, code?}`（监听失败、配置加载失败等） |

Wails 绑定方法：`GetSnapshot`、`SaveConfig`、`StartServer`、`StopServer`、`RestartServer`、`ClearLogs`、`ClearAudit`、`SetAuditEnabled`、`GetAutostart`、`SetAutostart`。

---

## 测试与质量验证

```powershell
# 需先按“从源码构建与安装”初始化 Wails 子模块并应用补丁
# Go 静态检查与竞态测试（包含 SDK 夹具集成测试，不启动 Wails 窗口）
go vet ./...
go test -race ./...

# 仅核心包（较慢的并发压力测试可用 -short 跳过）
go test -race ./internal/...

# 可选：使用真实 TexSolve MCP（默认 D:\TexSolve\bin\texsolve-mcp.exe，可用 MCPPROXY_TEXSOLVE_MCP 覆盖）
# 验证多会话/多连接共享同一上游、持久化上下文共享，并监控 texsolve-mcp 进程始终只有一个
go test -race ./internal/app -run TestTexSolveMCPSingleInstanceMultiSession -v

# 前端类型检查与生产构建
cd frontend; npm run build; cd ..

# 完整桌面构建（Windows 11）
wails3 build
```

测试覆盖概要：

- **单元测试**：配置严格解析/默认合并/`${VAR}` 展开/原子保存/差异计算；协议版本与时代分类、JSON-RPC 消息保真、Modern 头部与 Base64 哨兵校验、初始化缓存与指纹、请求 ID/进度令牌映射、订阅引用计数、日志级别聚合与过滤、SSE 编解码；遥测环形缓冲、脱敏截断、事件批处理与背压、gopsutil 指标采样；桌面参数解析与绑定层。
- **集成测试（官方 Go SDK v1.9.1 夹具服务器）**：Legacy/Modern × stdio/HTTP 四类夹具，覆盖共享单实例与上游只初始化一次、初始化改写、进度令牌还原、取消、订阅/日志过滤、上游主动请求唯一在飞策略、Modern `subscriptions/listen` 长流、HTTP 上游 JSON/SSE 透传与自定义头、GET 405 容忍、404 会话丢失重建、崩溃恢复与能力指纹、热应用差异矩阵（禁用/启用/修改/端口切换/删除/校验失败回滚）以及 Host/Origin/体积/方法/会话等安全边界。
- **并发测试**：32 个 Legacy 并发会话 × 128 个在飞请求（`-race` 下零竞态），断言单上游进程与初始化仅一次。
- **架构测试**：核心包不得导入 Wails 或桌面外壳包。

Windows 11 桌面手工冒烟清单（建议发布前逐项确认）：

1. `bin\mcpproxy.exe` 启动显示主窗口；`--hidden` 启动仅显示托盘图标。
2. 关闭主窗口后进程与端口仍在；从托盘“打开主界面”恢复窗口。
3. 二次启动不产生第二个进程/端口监听，并唤起已有主窗口。
4. 托盘服务器子菜单可启动、停止、重启实例，状态与主界面一致。
5. 托盘或设置页切换开机自启，检查 `HKCU\Software\Microsoft\Windows\CurrentVersion\Run` 中 `com.mcpproxy.app` 的创建/移除与 `--hidden`、`--config` 参数。
6. 从托盘“退出”后端口释放、无残留上游子进程，再次启动正常。
7. 配置管理新增/编辑/删除服务器与端口切换、字段级错误展示、掩码值显示、未保存确认与删除确认、端点 URL 复制。
8. 概览实时状态/指标、HTTP 上游资源显示 N/A；日志/审计增量、筛选、清除与审计开关正常。

本次实现已完成的自动化与冒烟验证：`go vet ./...`、`go test -race ./...`、前端类型检查与生产构建、`wails3 build`、Windows 桌面启动/主窗口渲染/端口监听/禁用路由 404/单实例二次启动退出冒烟。托盘菜单点击与开机自启注册项写入/移除属于需要交互或修改用户启动项的检查项，建议按上述清单人工确认。

---

## 已知限制与范围边界

- 仅支持 **Windows 11 x64** 运行验收；Linux / macOS 提供跨平台抽象与构建说明，不在首版运行验收范围。
- 不支持跨协议时代翻译：Legacy 下游只能与 Legacy 上游通信，Modern 下游只能与 Modern 上游通信。
- 不支持 `2024-11-05` 及 HTTP+SSE 上下游传输（配置校验阶段拒绝）。
- 不提供无头 CLI 运行模式、Docker、远程管理、HTTP 管理 API、TLS、鉴权或 CORS。
- 不导入 `mcpServers` 格式；不持久化日志、审计、监控历史或图表；不提供工具聚合/过滤/重命名/权限控制；不提供每服务器多进程池；不实现 OAuth 交互登录。
- Web UI 使用全量 Naive UI 引入，前端包体积较大（构建产物约 1.5 MB，gzip 约 416 KB）。
- 关闭主窗口隐藏到托盘时，Go 外壳在窗口关闭钩子中同步隐藏窗口，不弹出未保存修改确认；未保存的表单状态保留在隐藏窗口内，重新显示后可继续编辑。页面切换与取消/离开编辑时会弹出未保存确认，浏览器 `beforeunload` 也注册了提示。
- 打开自启时会修改当前用户注册表 `HKCU\...\Run`；请通过设置页或托盘关闭来自行清理。
- 本项目自行实现代理核心；只参考公开规范与同类项目的设计思路，不引用其代码。依赖限定为 Wails v3.1.0、官方 Go MCP SDK v1.9.1、gopsutil v4.26.11、Vue 3 / TypeScript / Vite / Naive UI。

---

## 故障排查

| 现象 | 排查方向 |
|---|---|
| 窗口显示“配置加载失败，代理未启动” | 修正配置文件 JSON 语法/字段后保存，或在 Web UI 配置页保存新配置恢复；错误详情显示在配置页顶部与 `app:error` 事件中。 |
| 监听端口不可用（端口占用） | 在配置页修改监听端口并保存；保存前会预绑定新端口，失败不会改动现有文件与监听。 |
| 服务器一直“重启中” | 查看“最近错误”与日志：命令不存在、握手失败、上游拒绝协议等；检查 `cwd`、命令路径、协议版本与上游是否支持所选版本。 |
| 下游 `initialize` 返回 `PROTOCOL_MISMATCH` | 上游被 `auto` 锁定为 Modern；若需服务 Legacy 下游，在配置中把该服务器 `protocol` 显式设为 `2025-11-25` / `2025-06-18` / `2025-03-26`。 |
| Modern 请求返回 HTTP 400 纯文本 | 上游锁定为 Legacy；双时代客户端会自动回退到 Legacy `initialize`，或把 `protocol` 改为 `auto`/`2026-07-28` 并对齐上游能力。 |
| 请求返回 `REQUEST_TIMEOUT` | 检查该服务器或 defaults 的 `requestTimeoutMs`；0 表示不限制。Legacy GET SSE 与 Modern `subscriptions/listen` 不受该超时影响。 |
| 浏览器/脚本访问返回 403 | 仅允许 `Host: 127.0.0.1:<port>` / `localhost:<port>` 与同源 `Origin: http://127.0.0.1:<port>` / `http://localhost:<port>`；代理不提供 CORS。 |
| 开机自启未生效 | 确认已在设置页或托盘开启，检查当前用户注册表 Run 项；若使用 `--config`，确认自启参数保留了该路径。 |
| 二次启动没有新窗口而是退出 | 设计行为：单实例锁唤起已有主窗口并退出新进程。 |

---

## 许可证

本项目采用 [Apache License 2.0](LICENSE) 许可，版权归 CloudSwordSage 所有。
