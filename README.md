<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="icons/icon-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="icons/icon-light.svg">
    <img alt="Mihomo App Router" src="icons/icon-light.svg" width="108">
  </picture>
</p>

# Mihomo App Router

**简体中文** | [English](README.en.md)

一个极简、轻量的 Windows **按文件夹分流** 代理启动器，基于 **Mihomo** 内核与 **Wintun** 虚拟网卡。

适合已经拥有现成上游代理端口（如本地代理客户端、局域网软路由 / 旁路由或多端口出口）的用户：**只接管你选中的程序目录，其余所有软件直连并使用系统自带 DNS**。

---

## 为什么做这个工具？

- **纯按进程工具的 DNS 痛点**：Windows 的域名解析经常由系统 DNS 服务代为发出，单纯按进程转发容易出现 DNS 污染；而开启全局 DNS 代理又会把所有国内域名送去远端解析，增加延迟。
- **重型客户端的资源开销**：完整的桌面代理客户端往往附带 WebView2 / Electron、订阅管理与海量规则集。
- **本项目的定位**：**只做「程序目录 → 上游代理策略」的极简分发外壳**。纯 Go 标准库实现，零第三方依赖，常驻托盘内存仅数 MB，网页配置面板按需打开。

---

## 功能特性

- **多策略 + 多端口分流**：可同时配置多个命名上游出口（支持 `SOCKS5` / `HTTP`、可选用户名密码认证、独立 UDP 与 QUIC 443 回退开关）。
- **多种规则匹配方式（兼容版本号更新）**：
  - **精确目录 / 单 `.exe`**：调用 Windows 原生目录或文件选择框，自动生成 `PROCESS-PATH-REGEX` 规则（自动转义空格、括号、逗号等特殊字符）。
  - **通配符（推荐用于带版本号目录）**：支持 `*` 单层 / `**` 多层（例如 `C:\Apps\app-*`、`C:\Apps\app-*\App.exe`）；软件升级换版本号后无需重配。点击任意规则旁的 **`exe` 徽章** 可弹窗浏览、搜索并复制具体命中的 `.exe` 路径（通配目录还可查看命中目录列表）。
  - **纯进程名**：直接输入 `DemoApp.exe`（或 `tool-*.exe`），不含路径分隔符时按进程名匹配（精准单名自动生成原生 `PROCESS-NAME` 规则）。
  - **高级正则**：以 `regex:` 开头（例如 `regex:(?i)^D:[\\/]Apps[\\/]Tool-v\d+[\\/].+$`），保存前自动校验 RE2 语法并拦截会破坏规则语法的英文逗号 `,`。
- **策略与规则双重排序**：策略列表和规则列表均支持 **`↑` / `↓` 按钮**与 **`⋮⋮` 实时拖拽排序**（带浮动预览与虚线占位，支持连续拖动）；排在 `#1 · 默认` 的策略作为默认回退出口；生成规则时自动按 **精确单程序 > 通配单程序 > 进程名 > 精确目录（深层优先）> 通配目录 > 正则** 优先级生效。
- **未命中流量零延迟直连**：所有未命中代理目录或单程序的流量统一走 `MATCH,DIRECT`；「全局直连 DNS」留空时自动跟随 **Windows 系统自带 DNS（`system`）**，也可填写自定义 DNS 地址。
- **实时连接监控、排序、自定义列 & 一键补漏**：可按「全部连接 / 仅看代理 / 仅看指定策略」筛选活跃连接；表头支持点击三态循环排序（自动刷新保留排序，流量列首次点击按总流量降序）、**左右拖动调整列顺序**、**拖动列边缘调整列宽**（自动保存在 `localStorage`，提供「重置列」按钮）；发现外部子进程时，可一键点击 **`+ 加入此目录`** 或 **`+ 仅此程序`**。
- **防回环与进程托管**：默认排除局域网 / 回环网段（及公网上游 IPv4）出 TUN 路由；强制排除自身进程；通过 Windows `JobObject`（`KILL_ON_JOB_CLOSE`）绑定内核子进程，退出不留孤儿进程；内置单实例互斥锁。
- **轻量跨尺寸 Web UI**：
  - 支持 **浅色 / 深色 / 随系统** 三种颜色模式（首屏防闪烁 + 实时跟随系统变化）。
  - 全部 4 个功能区支持独立**折叠 / 展开**（状态记忆在 `localStorage`，折叠时仍保留数量/状态摘要徽章），且目录/文件选择弹窗自动置顶显示。
  - 大字号排版，**宽屏双栏仪表盘**（`≥ 1360px`）与 **竖屏自适应卡片视图**（`≤ 820px`，无横向滚动条）。
  - 页头集成 **「开机自启」**（通过 Windows 计划任务在用户登录时以管理员权限静默启动到托盘，免 UAC 弹窗且不自动弹浏览器）、**「启动时自动开启」** 开关与 **测试连接**（含 SOCKS5 握手与认证测试）。
- **端口冲突预防**：通过独立的 `config/launcher.ini` 配置面板、内核 API 与本地 DNS 端口；设为 `0` 或遇到端口被占用时自动分配空闲端口。

---

## 工作原理

```text
                          ┌── 命中代理目录 ──→ 对应策略 (SOCKS5 / HTTP) ──→ 上游远端解析域名与转发
Windows 程序流量 ──→ TUN ─┤   (可选拦截该目录 UDP 443，让 QUIC 自动回退 TCP)
  (Wintun 虚拟网卡)       │
                          └── 未命中代理目录 ──→ MATCH,DIRECT ──→ 系统自带 DNS / 本地自定义 DNS 直连
```

- **命中代理目录的程序**：域名不会发往本地 DNS 污染链路，而是通过 `Fake-IP` + `sniffer` 交给上游代理在远端解析。
- **未命中代理目录的程序**：直接通过 `system`（或自定义本地 DNS）解析真实 IP 并直连本机网卡。
- **停止代理或退出程序**：虚拟网卡销毁，系统网络完全恢复原状。

---

## 目录结构

```text
Mihomo-App-Router/
├── mihomo-app-router.exe  # 轻量托盘启动器（双击运行，由 src/ 编译）
├── README.md                 # 项目说明文档
├── LICENSE                   # GPL-3.0 开源协议
├── THIRD_PARTY_LICENSES.txt  # 整合包内第三方组件协议说明
├── config/                # 配置文件目录（运行时自动生成个人文件）
│   ├── launcher.ini       # 启动端口配置（可安全提交的默认模板）
│   ├── settings.json      # 个人策略与目录配置（已加入 .gitignore）
│   └── mihomo.yaml        # 每次启动内核时自动生成（已加入 .gitignore）
├── core/                  # 内核与虚拟网卡驱动（需自行放入）
│   ├── mihomo.exe         # 官方 Mihomo 内核
│   └── wintun.dll         # 官方 Wintun 驱动 (amd64)
├── icons/                 # 应用图标（双主题）
│   ├── icon-light.svg     # 浅色版 （主图标）
│   ├── icon-dark.svg      # 深色版 
│   └── app.ico            # 多尺寸 Windows 图标（16/32/48/256px，嵌入 exe）
└── src/                   # Go + 前端源码
    ├── build.ps1          # 一键生成资源、测试并编译脚本
    ├── go.mod             # 零第三方依赖
    ├── *.go
    ├── assets/            # 托盘图标 PNG（双主题，内嵌进二进制）
    ├── cmd/icosyso/       # 纯 Go 的 .ico → .syso 资源打包工具
    └── web/index.html     # 内嵌单文件 Web 配置面板
```

> 程序优先读取 `core/` 与 `config/`，同时兼容早期将 `mihomo.exe`、`wintun.dll`、`settings.json`、`launcher.ini` 放在根目录的平铺布局。

---

## 快速开始

### 方式一：开箱即用（推荐）
直接前往本仓库 **Releases** 页面下载 **`mihomo-app-router-full-windows-amd64.zip`**（已由 GitHub Actions 自动内置官方 `mihomo.exe` 与 `wintun.dll`），完整解压到任意目录后，直接双击 **`mihomo-app-router.exe`** 即可使用。

### 方式二：精简版 / 从源码编译（自行准备内核）
如果你下载的是 **`mihomo-app-router-lite-windows-amd64.zip`** 或自行从源码编译，请从官方渠道下载以下两个文件并放入 `core/` 目录：

1. **Mihomo 内核**：前往 [MetaCubeX/mihomo Releases](https://github.com/MetaCubeX/mihomo/releases) 下载 `mihomo-windows-amd64-*.zip`，解压出可执行文件并重命名为 `mihomo.exe`，放入 `core/mihomo.exe`。
2. **Wintun 驱动**：前往 [Wintun 官网](https://www.wintun.net/) 下载最新压缩包，解压 `bin/amd64/wintun.dll`，放入 `core/wintun.dll`。

### 启动与配置
1. 双击运行 `mihomo-app-router.exe`。由于创建 Wintun 虚拟网卡需要管理员权限，请允许弹出的 **UAC 提权提示**。
2. 默认浏览器会自动打开配置面板（之后可随时**左键点击**右下角托盘图标打开，或**右键托盘菜单**启停 / 重启 / 退出）。
3. 在 **上游代理策略** 中配置你的代理服务器地址与端口（如局域网代理或本地客户端端口），点击 **测试连接** 确认握手正常后保存。
4. 在 **代理文件夹 / 单程序** 中点击 **+ 选择文件夹** 或 **+ 选择 .exe**，添加需要代理的程序目录或单个可执行文件并绑定对应策略。
5. 点击右上角 **启动代理**，托盘图标会根据系统任务栏深浅色自动切换冰晶/曜石样式，并在运行中于右下角叠加**绿色状态圆点**。

---

## 详细配置说明

### 启动端口配置：`config/launcher.ini`
如果本机其他软件占用了默认端口，可直接用文本编辑器修改 `config/launcher.ini` 后重启程序：

```ini
# 设为 0 表示启动时自动分配空闲端口
ui_port=17891
controller_port=19090
dns_port=1053
```

即使指定的端口仍被占用，程序也会自动回退到本机空闲端口，并在「全局直连 DNS」卡片下方显示当前实际监听端口。

### 传输选项说明（每个策略独立）
| 选项 | 说明 |
| :--- | :--- |
| **启用 UDP (SOCKS5)** | 允许通过 SOCKS5 转发 UDP 流量（如联机游戏、语音等）。仅对 SOCKS5 协议有效。 |
| **拦截 UDP 443 (QUIC 回退 TCP)** | 仅拒绝发往 UDP 443 的 QUIC / HTTP3 流量，促使客户端自动回退到更稳定的 TCP 443（HTTPS），**不影响其他端口的 UDP 转发**。 |

### 全局直连 DNS 与 Fake-IP 过滤
- **留空（默认）**：生成配置时 `nameserver`、`direct-nameserver`、`proxy-server-nameserver` 均使用 `system`（跟随 Windows 网卡 DNS）；`default-nameserver` 保留纯 IP 引导地址。
- **自定义**：填入一个或多个 DNS 地址（逗号分隔），未命中代理目录的域名将通过这些地址解析。
- **Fake-IP 持久化与缓存清理**：默认启用 `profile.store-fake-ip: true`（映射持久化在 `config/cache.db`），并在停止或重启内核时自动刷新 Windows DNS 缓存，减少陈旧 Fake-IP 导致的直连软件卡顿。
- **Fake-IP 过滤列表**：内置局域网、NTP、STUN 及常见国内音乐流媒体域名（可在面板折叠展开查看）；如需为特定域名直接返回真实 IP，可在「自定义 Fake-IP 过滤域名」文本框中按行或逗号追加，保存应用后自动去重合并。
- 注意：使用 `system` 时，请确保物理网卡的 DNS 没有指向 `127.0.0.1`，以免造成解析回环。

### 命令行参数
| 参数 | 说明 |
| :--- | :--- |
| `--no-elevate` | 不自动请求 UAC 提权（仅用于调试查看界面） |
| `--no-tray` | 无系统托盘模式运行（终端 Ctrl+C 退出） |
| `--no-browser` | 启动时不自动打开浏览器 |
| `--ui-port <端口>` | 临时覆盖 `config/launcher.ini` 中的面板端口 |
| `--auto-start` | 启动后自动拉起 Mihomo 内核 |

---

## 从源码编译

环境要求：**Go 1.22+**，Windows 10/11（amd64）。项目**无任何第三方 Go 依赖**，无需 `CGO` 或 `gcc`。

```powershell
# 方式一：使用内置脚本（自动运行 vet、单元测试并输出 ..\mihomo-app-router.exe）
powershell -ExecutionPolicy Bypass -File .\src\build.ps1

# 方式二：手动编译
cd .\src
$env:CGO_ENABLED="0"
go run ./cmd/icosyso -ico ..\icons\app.ico -out rsrc_windows_amd64.syso
go vet ./...
go test -v ./...
go build -ldflags "-H=windowsgui -s -w" -o ..\mihomo-app-router.exe .
```

仓库同时包含 GitHub Actions 工作流（`.github/workflows/release.yml`），推送代码时自动测试与构建；推送 `v*` 标签时会自动从官方拉取最新 `mihomo.exe` 与 `wintun.dll`，一次性打包发布 **`full`（开箱即用整合包）** 与 **`lite`（精简外壳版）** 两个压缩包。

---

## 常见问题（FAQ）

### 1. 本机已经运行了 Clash（Clash Verge / Mihomo Party / Clash for Windows 等），会冲突吗？
**可以和平共存、串联使用，但切勿同时开启两个 TUN（虚拟网卡）模式：**

- **推荐搭配方式（不会冲突）**：在 Clash 客户端中**关闭 TUN 模式**（建议同时关闭「系统代理」，以便未命中目录的程序纯直连），仅保留 Clash 监听本地代理端口（例如 `127.0.0.1:7890`），再将该端口填入本工具的 **上游代理策略**。
  - 本工具默认仅使用 `17891`（面板）、`19090`（控制 API）、`1053`（本地 DNS），不占用 Clash 常用端口；即使发生占用也会自动切换空闲端口。
  - 内核进程由 `JobObject` 独立托管，配置目录完全隔离，退出时不会误杀本机 Clash 进程，也不会修改系统代理或 Clash 配置。
  - `127.0.0.0/8` 与常见局域网段已默认排除出 TUN 路由，直连本机 Clash 端口不会产生回环。
- **严禁同时开启双 TUN 模式**：本工具启动代理后会创建 Wintun 虚拟网卡并接管默认路由、`53` 端口 DNS 与 `198.18.0.1/16` Fake-IP。如果 Clash **同时**开启 TUN 模式，两张虚拟网卡会争抢路由与 DNS 劫持，导致断网、解析错乱或流量回环。
- **额外注意两点**：
  1. **不要把 Clash 客户端自身的安装目录加入「代理文件夹」**，以免 Clash 自身出站流量回环（未加入目录时默认 `MATCH,DIRECT`，不会回环）。
  2. 如果本机物理网卡的 DNS 曾被其他代理工具固定为 `127.0.0.1`，且本工具「全局直连 DNS」留空（走 `system`），可能造成本地 DNS 回环；请将物理网卡 DNS 恢复为自动获取，或在面板中填写具体直连 DNS。

### 2. 明明添加了程序主目录，为什么部分请求还是没走代理？
有些软件会调用安装目录以外的外部子进程（例如用户数据目录、系统工具目录里的可执行文件）。切换到面板的 **实时连接** 标签页，找到对应进程路径后点击 **`+ 加入此目录`** 即可补齐。

### 3. 为什么需要管理员权限？
在 Windows 上通过 Wintun 创建虚拟网卡与自动配置路由需要管理员权限。程序不会修改你的系统代理设置，退出后虚拟网卡即自动移除。

### 4. 杀毒软件误报怎么办？
使用 Go 编译且带有提权 / 启动子进程行为的未签名本地工具，偶发会被部分安全软件误报。你可以直接审查 `src/` 下的全部源码（零外部依赖），并使用 `src/build.ps1` 自行从源码编译。

### 5. 支持 macOS 或 Linux 吗？
目前托盘、文件夹选择对话框、提权与 `JobObject` 托管均基于原生 Windows API 实现，仅支持 Windows。

---

## 安全性说明

- 本地 Web 配置面板严格绑定在 `127.0.0.1`，不对外网或局域网暴露。
- 所有 `POST` 接口均校验 `Origin` 来源头，防止跨站请求伪造（CSRF）。
- Mihomo 的 `external-controller` 每次启动都会随机生成 128 位 `secret`。
- 使用 `config/settings.json` 存储个人配置，且已加入 `.gitignore`，防止误提交敏感信息。

---

## 开源协议与致谢

- 本项目的架构设计、源码实现与文档由作者与 Google Antigravity 协作完成。
- 本项目源码基于 [GNU General Public License v3.0 (GPL-3.0)](LICENSE) 开源。
- 源码仓库本身不提交第三方二进制文件；GitHub Releases 提供的开箱即用整合包（`full`）内置以下官方未修改组件，具体协议与出处见 [THIRD_PARTY_LICENSES.txt](THIRD_PARTY_LICENSES.txt)：
  - [MetaCubeX/mihomo](https://github.com/MetaCubeX/mihomo)（GPL-3.0）
  - [Wintun](https://www.wintun.net/)（GPL-2.0）

## 免责声明

本项目为个人自用极简工具，按“原样（AS IS）”开源分享，不提供任何形式的明示或暗示担保。请严格遵守当地法律法规与相关软件服务条款，合理合法使用网络工具。
