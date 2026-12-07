# `she11_commander --webui` 开发任务书（工程规范与验收标准）

> 本文档为 `she11` 项目 `commander --webui` 功能的正式开发任务书，可直接交付给 AI 或开发者按步骤实现。
> 视觉与交互原型请以 **[`demo/webui_demo_gemini_v2.html`](../demo/webui_demo_gemini_v2.html)** 为基准。

---

## 1. 目标与核心约束（不可违反）

1. **纯本地内部服务**：
   - 后端 HTTP / WebSocket 服务**强制绑定 `127.0.0.1:<port>`**。
   - **禁止**在配置文件或界面中提供修改监听 IP 的入口（仅允许修改端口号 `port`），防止误暴露到 `0.0.0.0` 或公网。
   - 定位为个人可信主机上的本地桌面前端：**不做登录界面、不做密码/Cookie 鉴权、不做会话过期踢出**。
2. **与 CLI / MCP 的 TOML 完全独立**：
   - `--webui` 模式**不读取** `she11_commander.toml`，也不提供“从 TOML 导入”功能。
   - 保持现有 CLI（`--check-server` / `--list-client` / `--start-shell` / `--exec` / `download` / `upload`）与 `--mcp {stdio|http}` 行为 100% 不受影响。
3. **跨平台与 `builder.py` 构建兼容**：
   - 必须保持 `CGO_ENABLED=0`（见 `builder.py`），**禁止引入 CGO 依赖**（包括 SQLite C 绑定）。
   - 前端静态资源（HTML/CSS/JS 及预先打包好的 `xterm.js` + `addon-fit`）通过 Go 标准库 `//go:embed` 直接嵌入二进制；**禁止**在 `builder.py` 中引入 Node.js / npm 编译步骤。
   - 必须通过 `builder.py` 中 `check_artifact()` 的敏感字面量检查（前端与后端代码中均不得出现 `reverse shell`、`backdoor `、`C2 panel`、`payload.exe` 字样）。
4. **WebUI 不包含 `exec`（单次执行）**：
   - `exec` 保留给 CLI / MCP 批量脚本；WebUI 仅提供**中继管理、设备列表（含别名记忆）、专注式 PTY 终端、远程文件浏览与传输、自定义配置**。

---

## 2. 数据持久化设计：`she11_webui.json`

### 2.1 文件路径与自生成规则（关键）

- **固定存放于可执行文件同级目录**：
  - 使用 `os.Executable()` 获取运行目录，路径固定为 `<exe_dir>/she11_webui.json`。
  - **禁止回退到当前工作目录（CWD）读写**，确保用户从任意路径调用 `commander.exe --webui` 时始终读写同一份数据。
- **启动自生成模板**：
  - 当 `<exe_dir>/she11_webui.json` 不存在时，`--webui` 启动阶段自动生成一份标准默认模板文件并落盘（POSIX 下文件权限建议 `0600`），随后正常加载启动，不得报错退出。
- **原子写入与并发安全**：
  - 内存中由 `sync.RWMutex` 保护；每次写盘采用 **写入同目录临时文件 -> Sync -> `os.Rename` 覆盖**，避免异常中断损坏 JSON。

### 2.2 JSON Schema（默认模板）

首次自生成模板如下（`servers` 默认为空数组 `[]`，需用户在界面中手动添加）：

```json
{
  "version": 1,
  "webui": {
    "port": 18080,
    "theme": "dark",
    "show_offline_remembered": true
  },
  "general": {
    "shell_type": "default",
    "transport": "auto",
    "ip_protocol": "auto",
    "timeout": 10
  },
  "transfer": {
    "compress": "zstd",
    "zstd_level": "default",
    "rate": 0,
    "max_size": 0,
    "idle_timeout": 300,
    "overwrite": false
  },
  "servers": [],
  "clients": {}
}
```

字段说明：
- `webui.port`：WebUI 本地监听端口（默认 `18080`，合法范围 `1..65535`，界面校验建议提示 `1024..65535`）；IP 固定 `127.0.0.1` 不落盘、不可改。
- `servers[]`：元素结构：
  ```json
  {
    "id": "srv-1",
    "name": "relay-hk-01",
    "addr": "hk.example.com:2079",
    "password": "CHANGE-ME",
    "enabled": true
  }
  ```
- `clients`：以 8 位 `client_id` 为 key 的对象（用于别名与离线记忆）：
  ```json
  "k7jfe5qf": {
    "alias": "公司主力开发机",
    "note": "Win11 办公环境",
    "tags": ["dev", "win"],
    "last_hostname": "WIN11-DEV-BOX",
    "last_os": "windows",
    "last_arch": "amd64",
    "last_seen": "2026-12-07T22:00:00+08:00"
  }
  ```

---

## 3. UI 架构与交互规范（对齐 `demo/webui_demo_gemini_v2.html`）

### 3.1 左侧可折叠导航栏

- 支持展开/折叠切换（展开约 `240px`，折叠为 `62px` 图标栏）。
- 顶部三大分类：
  1. **服务器列表**：展示中继数量徽标，点击进入中继管理页。
  2. **客户端列表**：展示在线节点数量徽标，点击进入设备总览表。
  3. **自定义配置**：点击进入全局参数与 `webui.port` 配置页。
- 下方 **「已打开的专注页」** 快捷列表：
  - **别名显示规则（重要）**：若节点已设置 `alias`，**左侧栏仅显示 `alias`，不显示 8 位 `id`**；未设置 `alias` 时显示 `hostname`（若也无则显示 `id`）。
- 底部状态徽标：显示 `127.0.0.1:<port>` 与配置文件状态。

### 3.2 主视图 1：服务器列表

- 默认 0 服务器时展示引导空状态卡片 +「手动添加中继服务器」按钮。
- 支持功能：
  - 添加 / 编辑 / 删除中继（`name`、`addr`、`password`）；
  - 启用/禁用开关（禁用后不参与探测与客户端拉取）；
  - 探测健康状态（复用 `Commander.probeServers`）：展示在线/不可达状态、传输方式、连接数、Relay Uptime。
  - 安全回显：编辑或列表接口返回时，密码字段返回掩码（如 `has_password: true`），仅在用户主动输入新密码时覆盖。

### 3.3 主视图 2：客户端列表

- 合并所有已启用中继返回的在线客户端（复用 `Commander.queryClients` 去重逻辑），并与 `she11_webui.json` 中的 `clients` 映射合并：
  - 在线节点自动刷新 `last_hostname`、`last_os`、`last_arch`、`last_seen`。
  - 当 `webui.show_offline_remembered == true` 时，保留展示已记录过别名/备注但当前不在线的历史节点（标记为离线，禁用连接按钮）。
- **详细信息展示**：客户端列表表格内**始终显示完整信息**（`alias` + **8 位 `id`** + `hostname` + `os/arch` + `username` + `observed_addr` + `via/relays` + `tags` + 支持内联修改别名）。
- **点击进入专注页**：
  - 点击「进入专注页 (Shell / 文件)」后，进入独立专注工作区（支持页面内顶栏多设备标签切换，并支持 `window.open('/client/<id>', '_blank')` 在浏览器新标签页独立打开）。

### 3.4 主视图 3：专注工作页（单节点独立视角）

- 顶部工具栏：返回列表、节点别名（可编辑）、`id`、`os/arch`、`via` 中继、视图切换器（**专注终端 / 文件管理 / 终端+文件分屏**）、新窗口打开按钮、右侧详情抽屉开关。
- **交互式 PTY 终端（核心）**：
  - 前端使用本地内嵌的 **`xterm.js` + `@xterm/addon-fit`**，通过 **WebSocket 二进制帧**与后端双向透传 PTY 流。
  - **完整保留 TUI 兼容能力**：`vim`、`nvim`、`tmux`、`htop`、PowerShell 彩色输出、中文宽字符及窗口大小自适应（前端 resize 时发送控制消息，后端触发 `proto.TResize`）。
  - 支持同一设备下多终端标签（`start_shell`）、`Ctrl+C`（发送 `\x03`）、清屏、关闭会话（`shell_close`）。
- **远程文件管理与传输**：
  - 目录浏览与详情预览：复用 `Commander.inspectFile`（`file_list` / `file_stat` / `file_read`），无 `file_inspect` 能力的旧版客户端需清晰提示 `capability_unsupported`。
  - **下载 (`file_get`)**：复用 `Commander.transferDownload`，在服务端暂存或流式输出给浏览器触发 HTTP 文件下载（`Content-Disposition: attachment`），并在界面展示实时进度与 `SHA-256` 校验结果。
  - **上传 (`file_put`)**：支持浏览器选择/拖拽文件上传至 Commander 临时目录，再由 `Commander.transferUpload` 按配置的 `compress`/`zstd_level`/`rate` 推流至目标客户端并校验 `SHA-256`。
- 右侧抽屉：实时编辑该设备的 `alias`、`tags`、`note`，展示 `sightings`、`caps[]` 和 `shells[]`。

### 3.5 主视图 4：自定义配置

- 提供表单编辑 `webui.port`、`webui.theme`、`webui.show_offline_remembered`、`general.*`、`transfer.*`（**不提供监听 IP 编辑项**）。
- 修改 `webui.port` 保存后写入 `she11_webui.json`，提示用户重启 `--webui` 后在新端口生效（或在端口冲突时给出明确报错提示）。
- 提供只读 JSON 结构预览（中继密码字段脱敏显示）。

---

## 4. Go 后端集成架构与模块划分

### 4.1 CLI 入口扩展（`src/cmd/she11_commander/main.go`）

新增命令行标志：
- `--webui`：启动 WebUI 服务并保持进程长驻（与 `--check-server`/`--list-client`/`--start-shell`/`--exec`/`--mcp` 互斥）。
- `--webui-port N`（可选，默认 `0` 表示使用 `she11_webui.json` 中的 `webui.port`）：临时覆盖本次监听端口（监听地址仍锁死 `127.0.0.1`）。
- `--no-browser`：仅启动服务并打印访问 URL（如 `http://127.0.0.1:18080`），不自动拉起浏览器（适用于 Termux、无桌面 Linux 或 SSH 端口转发场景）。

> 注意：在 `--webui` 分支下，**不要强制要求预先存在 `she11_commander.toml`**；若无 TOML，`Commander` 仍能以空配置初始化并从 `she11_webui.json` 动态读取中继与参数。

跨平台自动打开浏览器（`--no-browser` 未设置时）：
- Windows：`exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()`
- macOS：`exec.Command("open", url).Start()`
- Linux / Android：`exec.Command("xdg-open", url).Start()`（失败仅打印警告，不中断服务）

### 4.2 `src/commander` 新增文件建议

| 文件 | 职责 |
|---|---|
| `src/commander/webui_store.go` | `WebUIStore`：定位 `<exe_dir>/she11_webui.json`、缺失时生成默认模板、并发安全加载/原子保存、密码脱敏 DTO、别名与配置 CRUD |
| `src/commander/webui_server.go` | HTTP Server（强制 `127.0.0.1:<port>`）、静态资源路由（支持 `/client/{id}` SPA/直达）、中继 CRUD/探测 API、客户端合并列表 API、配置读写 API |
| `src/commander/webui_terminal.go` | WebSocket PTY 桥接：调用 `dialAuth` + `openSession`（`Mode: "pty"`）、双向透传 stdin/stdout 二进制流、接收前端 `resize` JSON 控制帧并发送 `proto.TResize`、处理 `proto.TExit` 与优雅关闭 `proto.TClose` |
| `src/commander/webui_files.go` | 文件浏览（包装 `inspectFile` 返回 JSON）、流式下载（`transferDownload` + SSE/轮询进度 + 临时文件清理）、浏览器上传（multipart 接收 -> `transferUpload` + 临时文件清理） |
| `src/commander/webui_embed.go` | `//go:embed all:webassets` 暴露静态文件系统给 `webui_server.go` |
| `src/commander/webassets/` | 内嵌前端源码（`index.html`、`app.css`、`app.js`、`vendor/xterm.js`、`vendor/xterm.css`、`vendor/addon-fit.js`） |

### 4.3 依赖与复用注意事项

1. **WebSocket 库选择**：推荐在 `go.mod` 引入纯 Go、无 CGO 的 `github.com/coder/websocket`（兼容 `CGO_ENABLED=0` 全平台交叉编译）。
2. **动态配置支持**：现有 `Commander` 结构体持有启动时的 `cfg`（如 `timeout`、`transport`、`ip_protocol`、`transfer.*`）。WebUI 操作应从 `WebUIStore` 读取最新的 `servers` 和运行时参数（或在每次调用前构造/同步轻量 `Commander` 视图），**不要把需要重启才能生效的中继增删强加给用户**（除修改 `webui.port` 外，中继增删与超时/传输参数应即时生效）。
3. **PTY 协议帧细节（已验证源码）**：
   - `Open` 请求需设置 `Mode: "pty"`, `Term: "xterm-256color"`, `ColorTerm: "truecolor"`, `Cols`, `Rows`, `Operator: "webui"`。
   - Resize 通过控制流发送：`lc.ctl.Send(proto.TResize, proto.Resize{SessionID: sid, Cols: cols, Rows: rows})`（参考 `src/commander/interactive.go` 的 `resizePoller`）。
   - WebSocket 建议使用**二进制消息（BinaryMessage）**承载终端原始字节流，使用**文本消息（TextMessage）**承载 JSON 控制信令（如 `{"type":"resize","cols":120,"rows":36}` 与 `{"type":"exit","code":0}`），避免转义开销并原生兼容二进制/UTF-8 粘包。
4. **单实例互斥锁**：沿用 `main.go` 现有的 `lock.Acquire(mutexName)`，并支持 `SIGINT` / `SIGTERM` 优雅关闭活跃 PTY 会话与 HTTP 服务。

---

## 5. HTTP / WebSocket 接口草案

| 方法 & 路径 | 说明 |
|---|---|
| `GET /` 及 `GET /client/{id}` | 返回内嵌前端页面（支持独立新窗口直接打开指定节点专注页） |
| `GET /api/state` | 返回脱敏后的配置、中继列表（无明文密码）、已记忆客户端映射 |
| `POST /api/servers` / `PUT /api/servers/{id}` / `DELETE /api/servers/{id}` | 中继增删改，立即持久化到 `she11_webui.json` |
| `POST /api/servers/probe` | 并发探测所有已启用中继（支持单节点探测），返回状态、协议、RTT、连接数 |
| `GET /api/clients` | 查询所有已启用中继的合并在线列表，并合并 `clients` 别名/离线记忆 |
| `PUT /api/clients/{id}/meta` | 更新指定节点的 `alias` / `tags` / `note` 并持久化 |
| `PUT /api/settings` | 更新 `webui.port`（锁死 IP 为 `127.0.0.1`）、`general`、`transfer` 并持久化 |
| `GET /api/ws/terminal?client_id=...&shell=...&cols=...&rows=...` | WebSocket 升级，建立实时 PTY 会话并双向桥接 |
| `GET /api/files/list?client_id=...&path=...&offset=...&limit=...` | 调用 `file_list` |
| `GET /api/files/stat?client_id=...&path=...` | 调用 `file_stat` |
| `GET /api/files/read?client_id=...&path=...&max_bytes=...` | 调用 `file_read` |
| `GET /api/files/download?client_id=...&path=...&compress=...` | 触发 `file_get` 并流式回传浏览器下载 |
| `POST /api/files/upload` | 接收浏览器 `multipart/form-data` 上传文件并调用 `file_put` 推送至客户端 |

---

## 6. 单元测试与验收清单

实现完成后必须逐项验证并全部通过：

1. **存储单元测试（`webui_store_test.go`）**：
   - 文件不存在时自动创建 `she11_webui.json` 默认模板，且 `servers` 为空、`webui.port == 18080`。
   - 读写路径严格基于指定目录（生产环境为 `os.Executable()` 目录），不随 `os.Chdir` 变化。
   - 增删中继、修改别名、修改端口后重启重新加载能完整还原；并发读写无 race（`go test -race`）。
2. **HTTP / 安全边界测试（`webui_server_test.go`）**：
   - 验证监听地址始终为 `127.0.0.1:<port>`，配置层不接收/不持久化非回环 IP。
   - 验证 `/api/state` 返回的中继信息不包含明文密码。
   - 验证修改别名、保存配置、空服务器提示逻辑正常。
3. **全量测试与交叉编译验证**：
   - `go test ./src/...` 全部通过。
   - `python builder.py commander --target windows -a amd64 --server-cert config/server_test.crt -o bin/test_commander.exe` 成功产出且 `check_artifact` 无敏感字面量警告。
   - `python builder.py commander --target linux -a amd64 --server-cert config/server_test.crt -o bin/test_commander_linux` 交叉编译成功（`CGO_ENABLED=0`）。
4. **手工联调验收**：
   - 删除 `she11_webui.json` 启动 `commander --webui --no-browser`，确认 exe 同级目录自动生成 JSON，且在其它任意 cwd 下启动仍读取该文件。
   - 在浏览器新增中继 -> 刷新页面中继仍在；给客户端设置别名 -> 左侧栏仅显示别名不显示 ID，客户端列表仍显示完整 ID 与详情；进入专注页打开 `vim` / `tmux` 并缩放浏览器窗口，验证终端行列自动适配且不花屏。

---

## 7. 实现状态（2026-12-07）

本功能已按任务书实现并通过验证。实际落地与设计书的差异如下，供后续维护参考：

| 项 | 状态 | 说明 |
|---|---|---|
| `she11_webui.json` 自生成 / 原子写 / 并发安全 | ✅ | `webui_store.go`，新增 `go test -race` 覆盖 |
| 中继 CRUD / 探测 / 密码脱敏 | ✅ | 密码只回传 `has_password`，不回传明文 |
| 合并客户端列表 / 别名 / 离线记忆 | ✅ | `queryClients` 合并 + `TouchClients` 单次落盘 |
| xterm.js + FitAddon 内嵌、WebSocket PTY、resize、exit/close | ✅ | 真实联调通过：`echo WEBUI_PTY_OK` 返回彩色 PTY 输出 |
| 文件 list / stat / read / download / upload | ✅ | 下载有 `X-She11-SHA256` 与 job 进度；上传 4 GiB 上限 |
| 文件管理多标签 | ✅ | 每个文件标签独立保存路径，可新建/切换/关闭；路径与列表互不影响 |
| 终端 + 文件分屏 | ❌ 已移除 | 按用户要求取消分屏，改为「专注终端 / 文件管理」两个独立模式，各自支持多标签 |
| 传输进度 | ⚠️ 简化实现 | 用 `/api/files/progress?id=...` 轮询代替 SSE |
| 主题切换 | ✅ | `webui.theme` 驱动 `data-theme`，dark/light |
| `--webui` / `--webui-port` / `--no-browser` | ✅ | 与 CLI/MCP 互斥；无 TOML 也能启动 |
| 监听地址锁死 127.0.0.1 | ✅ | `WebUI.listenAddr()` 硬编码，端口可来自 JSON 或覆盖参数；`--webui-port` 不持久化 |
| Origin 校验 | ✅ | 即使无鉴权也拒绝非回环 Origin（HTTP 与 WS 双重） |
| 前端原型 | ✅ 已对齐 gemini v2 | 侧栏折叠、顶栏工作区标签、三视图、专注页三分屏、右侧详情抽屉均按 `demo/webui_demo_gemini_v2.html` 重写 |
| 终端尺寸 | ✅ 自适应 | `term-surface` flex 填满剩余高度，FitAddon + ResizeObserver + 窗口 resize 三重适配 |
| 空 shell 默认值 | ✅ 已修 | WebSocket 未带 `shell` 时回退到 `general.shell_type`（之前会向客户端传空值导致打不开） |

实现文件：`src/commander/webui_{store,server,terminal,files,embed}.go`、`src/commander/webassets/`、`src/cmd/she11_commander/main.go`。
`--webui` 启动后访问 `http://127.0.0.1:<port>`；配置文件固定为可执行文件同级的 `she11_webui.json`。
