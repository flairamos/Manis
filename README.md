# Manis · Go 远程桌面控制

> **版本说明**
> - `main` / `v1` 分支：**v1.0 Web 版**，由 `manis-server` + `manis-agent` + `manis-viewer` 三个独立程序组成。
> - `v2` 分支：**v2.0 桌面版**，单一 `manis.exe`，同一软件既能被控制，也能主动控制别人。

## v2.0 桌面版

- 单一 Windows 桌面程序（WebView2），无需浏览器
- 同一软件双角色：`连接别人` / `我的设备` / `设置`
- 信令服务器可在设置页配置，留空则保持离线；也支持 `wss://` 公网地址
- 系统托盘、关闭到托盘、开机自启、安装包
- 地址簿 / 最近连接（本地保存）
- 多显示器选择（默认主显示器，可切换单屏或全部）
- 被控端本地确认、会话顶部横幅、剪贴板、文件传输、画质切换
- 会话期间阻止被控端显示器休眠/关闭，避免空闲后画面变黑（Windows 锁屏/安全桌面仍无法采集）
- 纯 Go、无 cgo、无 FFmpeg

### 快速开始（v2.0）

1. 运行 `dist\manis.exe`（或安装包）。
2. 首次启动会自动打开“设置”，填写信令服务器，例如：
   - 本机：`ws://127.0.0.1:8080/ws`
   - 公网：`wss://你的域名/ws`
3. 保存后，`我的设备` 页会显示 9 位 ID、临时密码和固定密码设置。
4. 在另一台电脑的 `连接别人` 页输入对方 ID 和密码即可。
5. 关闭窗口会最小化到托盘；托盘菜单可重新打开或退出。

### 构建（v2.0）

```powershell
.\build.ps1
```

产物在 `dist\`：

- `manis.exe`：桌面版主程序
- `manis-server.exe`：信令服务器
- `manis-agent.exe` / `manis-viewer.exe`：v1.0 兼容程序
- `manis-2.0.0-windows-amd64.zip`

安装包（需 Inno Setup 6）：

```powershell
iscc deploy\manis.iss
```

### v2.0 设置项

- 信令服务器、STUN 服务器
- 设备名称、文件传输目录、默认画质
- 固定密码（Argon2id 哈希）
- 连接时自动接受（无人值守，默认关闭）
- 开机自启

### v2.0 已验证

- 100MB 文件单次上传：约 30 MB/s，SHA-256 一致
- 100MB 文件单次下载：约 100 MB/s，SHA-256 一致
- 多显示器切换：主屏 / 副屏 / 全部
- 关闭到托盘、单实例、开机自启
- 空闲时会话保持（P2P 为准，信令短暂断开不中断）

---

## v1.0 Web 版

Manis 是一个用 Go 编写的 Windows 远程桌面工具，目标是**单文件、端到端直连、无中继**。当前仓库包含可运行的第一版 MVP：

- 被控端 Agent（Windows，GDI 屏幕采集 + SendInput 键鼠注入）
- 控制端 Viewer（本地 Web UI，浏览器内渲染画面）
- 信令服务器（设备注册、9 位 ID、连接协商、UDP 候选交换）
- 公网 STUN 候选发现 + UDP 打洞 + QUIC（TLS 1.3）直连
- 临时密码 / 固定密码、Argon2id 哈希、5 次失败锁定 5 分钟
- 被控端本地确认弹窗、会话中顶部常驻提示横幅（可一键断开）、本地状态页
- 双向文本剪贴板（≤100 KB）
- 双向文件传输（分块流式，支持 2GB+ 文件）
- 画质三档切换、FPS/码率/RTT 状态
- 纯 Go、无 cgo、无 FFmpeg，单 exe 分发

> 当前版本不做中继。打洞失败时会明确报错，不会把画面转发到服务器。

---

## 1. 快速开始（本机联调）

需要 Go 1.27+ 与 Windows 10/11。

```powershell
go build -o dist\manis-server.exe .\cmd\server
go build -o dist\manis-agent.exe  .\cmd\agent
go build -o dist\manis-viewer.exe .\cmd\viewer
```

打开三个 PowerShell：

```powershell
# 1) 信令服务器
.\dist\manis-server.exe -addr 127.0.0.1:8080 -data .\data\server.json

# 2) 被控端（auto-accept 便于本机测试；正式使用请去掉）
.\dist\manis-agent.exe `
  -server ws://127.0.0.1:8080/ws `
  -fixed-password test1234 `
  -auto-accept `
  -ui 127.0.0.1:8787

# 3) 控制端
.\dist\manis-viewer.exe -server ws://127.0.0.1:8080/ws -listen 127.0.0.1:8788
```

1. 浏览器打开 <http://127.0.0.1:8787> 查看被控端 ID 和临时密码。
2. 浏览器打开 <http://127.0.0.1:8788>，输入 ID + 固定密码 `test1234`，点击连接。
3. 连接成功后点击画面即可操作键鼠。

> 正式使用时不要加 `-auto-accept`，被控端会在密码验证通过后弹出 Windows 确认框。

---

## 2. 部署信令服务器

服务器只负责 ID 分配、连接协商和候选地址交换，不接触密码、屏幕或文件内容。

### Docker

```bash
docker compose -f deploy/docker-compose.yml up -d
```

或：

```bash
docker build -f deploy/Dockerfile -t manis-server .
docker run -d --name manis-server -p 8080:8080 \
  -v manis-data:/data manis-server
```

### 公网 + TLS

建议用 Nginx/Caddy 终止 TLS，将 `/ws` 反向代理到 `127.0.0.1:8080`。客户端使用：

```text
wss://your-domain.example/ws
```

也可以让服务器直接加载证书：

```bash
./manis-server -addr :8443 -tls-cert /etc/manis/fullchain.pem -tls-key /etc/manis/privkey.pem
```

### 注册密钥

公网部署建议设置共享注册密钥，防止任何人注册设备：

```bash
./manis-server -secret 'change-me'
./manis-agent -register-secret 'change-me' ...
```

### systemd

见 `deploy/manis-server.service`。

---

## 3. 被控端参数

```text
-server string          信令服务器 WebSocket 地址（默认 ws://127.0.0.1:8080/ws）
-name string            显示名称（默认计算机名）
-data-dir string        状态、证书、日志目录（默认 %APPDATA%\Manis\agent）
-fixed-password string  设置固定密码并保存 Argon2id 哈希
-auto-accept            跳过本地确认弹窗（无人值守模式）
-fps int                最大采集帧率（默认 20）
-quality int            JPEG 质量 1-100（默认 65）
-max-width int          超过该宽度时缩放（默认 1920）
-file-root string       文件共享根目录（默认 %USERPROFILE%\Downloads\Manis）
-ui string              本地状态页（默认 127.0.0.1:8787）
-no-ui                  关闭本地状态页
-stun string            逗号分隔的 STUN 服务器，默认内置公网列表
-register-secret string 与服务器一致的注册密钥
-log-level string       debug/info/warn/error
-log-file string        日志文件（默认 <data-dir>\agent.log，10MB 滚动，保留 5 份）
```

固定密码只在首次设置时以明文出现在命令行；之后只保存哈希。临时密码每次启动随机生成，可在本地状态页更换。

---

## 4. 控制端参数

```text
-server string   默认信令服务器（默认 ws://127.0.0.1:8080/ws）
-listen string   本地 Web UI 地址（默认 127.0.0.1:8788）
-no-open         不自动打开浏览器
-stun string     逗号分隔的 STUN 服务器
-log-level string
-log-file string
```

控制端不会把密码写入日志或 localStorage；页面只记住服务器地址和 ID。

---

## 5. 连接与安全设计

```text
Viewer ──WebSocket──> Signaling <──WebSocket── Agent
   │                                            │
   └──────── UDP 打洞 + QUIC/TLS 1.3 直连 ──────┘
```

1. Agent 首次启动生成设备 ID、自签名 ECDSA P-256 证书，向服务器注册并获得稳定 9 位 ID。
2. Viewer 输入 ID 和密码，服务器转发连接请求；密码**不经过信令服务器**。
3. 双方各自在同一个 UDP socket 上收集 host / STUN 候选地址，通过信令交换。
4. 双方向对方候选地址发送打洞探测包；收到对方真实源地址后，Viewer 向该地址发起 QUIC 握手。
5. Viewer 校验证书 SHA-256 指纹（由 Agent 注册时上报）并完成 TLS 1.3 握手。
6. Viewer 在控制流上发送密码；Agent 用 Argon2id 校验，连续 5 次失败锁定该 IP 5 分钟。
7. 密码正确后，Agent 弹出本地确认框（90 秒未响应自动拒绝）；允许后开始采集屏幕，并在屏幕顶部显示“正在被 XXX 远程控制”的常驻横幅，被控端可随时点“断开会话”。
8. 控制端在等待确认期间显示“等待被控端确认连接…”，被控端状态页显示“等待你在本机确认连接”；确认后才切换到“已连接”。
9. 视频、输入、剪贴板、文件各走独立 QUIC stream，互不阻塞。
10. 直连一旦建立就以 QUIC 状态为准：信令短暂断开不会中断会话；被控端会自动重连信令，控制端页面与本地服务断开会自动重连并恢复画面。

排查提示：如果控制端一直停在“等待被控端确认连接…”，请到被控端电脑点击确认框（可能被其他窗口挡住）；超时后两端都会明确报错，不会无限挂起。

如果在同一台电脑上同时运行 Agent 和 Viewer 做测试，被控画面会出现“镜中镜”递归，而且鼠标注入会反过来移动本机光标，形成回环。程序会自动降低帧率/分辨率并暂停远程鼠标移动，控制端会弹出提示；完整的鼠标测试请使用两台电脑。

性能说明：

- 采集使用 GDI `StretchBlt` 直接缩放到目标分辨率，不再整屏拷贝后再用 Go 缩放。
- 画面没有变化时跳过 JPEG 编码，只每 2 秒发一次心跳帧；因此**静止画面时 FPS 显示很低是正常现象**。
- 画质预设：流畅 10 FPS / 1024 宽 / 质量 35；均衡 15 FPS / 1280 宽 / 质量 55；高清 20 FPS / 1600 宽 / 质量 75。
- 工具栏 FPS 是实际发送帧率（每秒统计），不再是从会话开始累计的平均值。

安全边界：

- QUIC 强制 TLS 1.3；证书指纹固定，防止信令层被替换后中间人解密。
- 无中继：服务器只转发信令，不接触媒体流。
- 密码只保存在内存（临时密码）或以 Argon2id 哈希保存（固定密码）。
- 被控端本地状态页只监听 `127.0.0.1`，不对外暴露。
- 文件传输限制在 `-file-root` 目录内，路径穿越会被拒绝。

已知限制（MVP）：

- 只支持 Windows 被控端；Viewer 的浏览器可运行在任意平台。
- 没有中继，对称 NAT 可能失败（会明确报错）。
- 没有音频、多显示器单独选择、录像、远程终端、断点续传、服务安装、托盘图标。
- 被控端确认框是 Windows MessageBox，暂不支持“本次会话不再提示”复选框；无人值守请使用 `-auto-accept`。
- 输入法通过浏览器 `compositionend` 透传提交文本；复杂输入法候选框不会远程显示。
- Ctrl+Alt+Del 受 Windows 安全桌面限制，普通进程无法注入。

---

## 6. NAT 打洞说明

- 内置 STUN：Cloudflare、Google、QQ、小米、B 站等公网 STUN。
- 全锥形 / 受限锥形 / 端口受限锥形 NAT：通过双向同时打洞建立直连。
- 对称 NAT：双方会额外探测 STUN 映射端口附近的预测端口；若 NAT 按端口递增分配，仍有机会成功。
- 打洞失败：Viewer 会依次尝试已交换的 host / srflx 候选；全部失败后返回
  `direct P2P connection failed: no reachable candidate (relay is disabled)`。
- 可用 `-stun` 替换为自建 STUN（例如 coturn 的 `3478` 端口）。

---

## 7. 构建与测试

```powershell
# 全部测试
go test ./...

# 构建三个单文件
.\build.ps1
```

产物在 `dist\`：

- `manis-server.exe`
- `manis-agent.exe`
- `manis-viewer.exe`

`deploy\manis.iss` 是 Inno Setup 安装包脚本，可按需修改服务器地址后编译。

---

## 8. 目录结构

```text
cmd/
  agent/        被控端入口
  viewer/       控制端入口
  server/       信令服务器入口
internal/
  agent/        被控端会话、鉴权、文件、本地 UI
  viewer/       控制端会话、浏览器桥、文件 HTTP API
  signaling/    WebSocket 信令协议与服务端
  transport/    STUN、UDP 打洞、QUIC、帧格式
  capture/      Windows GDI 屏幕采集
  input/        Windows SendInput 键鼠注入
  clipboard/    Windows 剪贴板
  approval/     Windows 本地确认框
  security/     Argon2id、证书、指纹
  protocol/     双端共享协议类型
  logging/      滚动日志
deploy/         Docker、systemd、Inno Setup
```

---

## 9. 验收自测

- [x] 本机 Agent + Viewer：ID + 密码 10 秒内建立连接并看到画面
- [x] 鼠标移动 / 点击 / 滚轮、键盘按键注入
- [x] 文本剪贴板双向同步
- [x] 文件上传 / 下载，SHA-256 一致
- [x] 错误密码拒绝；5 次失败锁定
- [x] 断开后双方状态正确更新
- [x] 被控端顶部提示横幅显示，点击“断开会话”立即终止且横幅消失
- [x] 等待本机确认期间两端显示正确的等待状态；取消连接会立即关闭确认框
- [x] 90 秒未确认自动拒绝，不会无限挂起
- [x] 同一台电脑测试时自动降载并暂停远程鼠标移动，避免光标回环
- [x] 信令服务器中断/重启后 P2P 会话保持，控制端页面自动恢复
- [x] 控制端本地页面断开后自动重连并继续显示画面
- [x] 采集改为 GDI 直接缩放，静止画面跳过 JPEG 编码；FPS 为实时发送帧率
- [x] 打洞失败明确报错，不回落到中继
- [ ] 跨公网 NAT 组合矩阵（需要真实网络环境）
- [ ] 24 小时挂机内存/CPU 稳定性
- [ ] 100MB / 2GB 大文件与断点续传
- [ ] 安装包与开机自启

---

## 10. 后续路线

1. 托盘图标（已有顶部常驻提示横幅）。
2. 断线重连、会话恢复。
3. 多显示器选择、H.264 硬编、音频。
4. 文件断点续传与远程文件管理器增强。
5. Windows 服务安装、开机自启、静默升级。
6. 可选加密中继（与“纯直连”版本通过配置区分）。
