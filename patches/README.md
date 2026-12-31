# Wails v3 本地补丁维护说明

本目录记录 MCPProxy 对 Wails 库的本地局部补丁。`go.mod` 通过
`replace github.com/wailsapp/wails/v3 => ./third_party/wails/v3` 使用子模块中的源码，
不修改 Go 模块缓存。

## 上游基线

- 仓库：`https://github.com/wailsapp/wails`
- Tag：`v3.1.0`（annotated tag 指向的提交 `4b454e443f6f11ccb64679c5c3d3f3bf5e6fb440`）
- 子模块：`third_party/wails`（固定在上述提交，`.gitmodules` 设置 `ignore = dirty`）
- 模块根目录：`third_party/wails/v3`

## 补丁文件

- `patches/wails-v3.1.0-tray-menu-anchor.patch`
- 影响文件（相对 `third_party/wails/v3`）：
  - `pkg/application/systemtray_windows.go`
  - `pkg/application/systemtray_windows_test.go`

补丁只修改 Windows 托盘菜单定位：`openMenu()` 同时读取 `Shell_NotifyIconGetRect`
返回的图标矩形与当前光标位置。矩形有效且光标位于矩形内或距矩形不超过 32 物理像素时，
继续使用矩形左上角（保持原生任务栏与溢出区行为）；矩形无效或光标明显远离矩形时，
改用光标坐标（修复 MyDockFinder、yasb 等接管托盘渲染后菜单弹到隐藏原生任务栏位置的问题）；
两者都不可用时不弹菜单。未改变 Wails 公共 API、菜单内容或 `ShowAt()` 对齐逻辑。

已知行为变化：键盘触发的托盘菜单（光标远离图标矩形）会改用光标锚点；顶部栏场景下
`ShowAt()` 仍使用 `TPM_BOTTOMALIGN`，若菜单向屏幕上方溢出需要另行确认后再扩展补丁。

## 应用与校验

在仓库根目录执行（已在本地工作区应用过则不要重复执行）：

```powershell
git submodule update --init --recursive
git -C third_party/wails apply --directory=v3 ../../patches/wails-v3.1.0-tray-menu-anchor.patch
```

检查补丁是否已应用：

```powershell
git -C third_party/wails apply --directory=v3 --reverse --check ../../patches/wails-v3.1.0-tray-menu-anchor.patch
```

Linux / macOS 使用相同的 `git -C` 命令。CI 的 `.github/workflows/build-windows.yml`
会在检出代码时拉取子模块，并在 Go 检查与打包前自动应用补丁（已应用时跳过）。

校验命令（Wails 位于独立模块，需进入该模块目录运行其单元测试）：

```powershell
cd third_party/wails/v3
go test ./pkg/application -run TestSelectTrayMenuAnchor -count=1
cd ../../..

go vet ./...
go test ./...
wails3 build
wails3 package
```

项目根目录的 `go test ./...` 不会执行子模块内独立模块的测试，因此 Wails 补丁测试需按上述方式单独执行（CI 中同样需要执行）；根目录的 `go test ./...` 会通过 `replace` 编译并使用补丁后的 Wails 源码。

## Wails 升级与移除

1. 升级 Wails CLI（`go install github.com/wailsapp/wails/v3/cmd/wails3@<version>`）与
   `go.mod` 中的 `github.com/wailsapp/wails/v3` 版本。
2. 将子模块切换到目标版本：`git -C third_party/wails fetch --tags` 后
   `git -C third_party/wails checkout v<version>`，然后更新主仓库 gitlink。
3. 如补丁已随上游修复（重点检查 `pkg/application/systemtray_windows.go` 的 `openMenu()`
   及 `ShowAt()` 对齐逻辑），删除 `replace`、子模块与补丁说明，运行全量检查后提交。
4. 若上游尚未修复，从干净子模块重新应用旧补丁（`git apply --check` 会指出冲突）；按目标版本
   调整 `openMenu()` 锚点逻辑与测试后重新生成补丁：
   `git -C third_party/wails add -N v3/pkg/application/systemtray_windows_test.go` 与
   `git -C third_party/wails diff --relative=v3 -- v3/pkg/application > patches/wails-v3.1.0-tray-menu-anchor.patch`
   （新版本请同步重命名补丁文件并更新本说明、README、CI 中的文件名）。
5. 建议向 `wailsapp/wails` 提交 issue/PR，附上根因与复现信息；可引用相关讨论：
   - https://github.com/wailsapp/wails/issues/6161
   - https://github.com/yetone/magpie/issues/9975
   - https://learn.microsoft.com/en-us/windows/win32/api/shellapi/ns-shellapi-notifyicondataw

## 验收记录

测试日期：2027-01-01；环境：Windows 11 x64（2560×1600 @150% 主屏 + 1600×2560 @150% 副屏，左侧竖排原生任务栏）。

- 自动化：Wails 补丁包 `TestSelectTrayMenuAnchor` 13 个用例通过；项目 `go vet ./...` 通过；
  `go test ./...` 中 `TestTexSolveMCPSingleInstanceMultiSession` 因本机已运行用户自己的
  `texsolve-mcp.exe` 被环境前置条件拒绝，排除该测试后其余全部通过；`wails3 package` 通过
  （本机 NSIS 通过临时 PATH 提供，CI 由 `choco install nsis` 安装），生成
  `bin/mcpproxy.exe` 与 `bin/MCPProxy-amd64-installer.exe`，`go version -m` 确认产物使用
  `replace github.com/wailsapp/wails/v3 => ./third_party/wails/v3`。
- yasb 手测（临时配置：端口 18765、一个禁用示例服务器，不读写用户配置与自启项）：
  - 在 yasb 顶部栏展开面板右键 MCPProxy 图标，菜单底部与左侧对齐到当前光标/图标附近
    （屏幕右上区域），不再弹到原生任务栏托盘区。
  - 子菜单 `demo（已禁用）` 展开正常，显示“状态：已禁用 / 启动 / 停止 / 重启”且均为禁用态；
    无重复菜单。
  - “打开主界面”显示主窗口；主窗口显示 18765 端口与禁用实例。
  - “开机自启”显示为未勾选默认态（未点击切换，避免改动用户注册表）。
  - “退出”后进程退出、18765 端口释放，诊断日志记录 `application shutdown complete` 与
    `MCPProxy process stopped normally`。
- 原生任务栏手测（StartAllBack 临时展开左下角原生托盘区）：展开溢出面板后右键 MCPProxy
  图标，菜单出现在原生托盘图标附近；左键点击图标打开主窗口。
- 未实测项：本机未安装 MyDockFinder；未测试 yasb 顶栏直接固定图标（y≈25）时菜单是否向屏幕
  上方溢出；未测试键盘触发（Shift+F10/Applications 键，按代码逻辑光标远离矩形时会使用光标
  锚点）；未在副屏/底部、顶部、右侧任务栏上单独实测。上述项需在对应环境补测后再决定是否扩展
  `ShowAt()` 对齐逻辑。
