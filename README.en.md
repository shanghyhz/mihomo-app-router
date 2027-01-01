<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="icons/icon-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="icons/icon-light.svg">
    <img alt="Mihomo App Router" src="icons/icon-light.svg" width="108">
  </picture>
</p>

# Mihomo App Router

[简体中文](README.md) | **English**

A minimal, lightweight Windows proxy launcher for **folder-based traffic routing**, powered by the **Mihomo** core and the **Wintun** virtual network adapter.

Designed for people who already have an upstream proxy endpoint—for example, a local proxy client, a LAN router or gateway, or multiple proxy ports. **Only applications in the folders you select are routed through a proxy; all other applications connect directly using the system's DNS settings.**

---

## Why This Project?

- **DNS issues with process-based routing:** On Windows, DNS queries are often made by the system DNS service on behalf of applications. Routing solely by process can leave DNS queries exposed to tampering or poisoning. Sending *all* DNS queries through a proxy, on the other hand, can add unnecessary latency to domains that should resolve locally.
- **Resource overhead of full-featured clients:** Complete desktop proxy applications often bundle WebView2 or Electron, subscription management, and large rule sets.
- **This project's approach:** A minimal **application folder → upstream proxy policy** dispatcher. The launcher is written using the Go standard library, with no third-party Go dependencies. It typically uses just a few megabytes of memory while running in the system tray, and its browser-based configuration panel opens only when needed.

---

## Features

- **Multiple policies and proxy ports:** Configure multiple named upstream endpoints using `SOCKS5` or `HTTP`, with optional username/password authentication and per-policy UDP and QUIC/UDP 443 fallback settings.
- **Flexible rule matching (version-update friendly):**
  - **Exact folder / single `.exe`:** Use topmost native Windows folder and file picker dialogs (opening on the active cursor monitor above the browser) to add an application directory (including `.exe` files in all subdirectories) or an individual `.exe` (exact match). Automatically generates `PROCESS-PATH-REGEX` rules, properly escaping special characters such as spaces, parentheses, and commas.
  - **Wildcards (recommended for versioned folders):** Support `*` (single segment) and `**` (multi-level subdirectories)—for example, `C:\Apps\app-*` or `C:\Apps\app-*\App.exe`. Rules keep matching across app updates. Click any rule's **`exe` badge** to open a modal listing, filtering, and copying the exact matched `.exe` paths (plus matched directories for wildcard folders).
  - **Bare process names:** Enter a name without path separators such as `DemoApp.exe` (emits a native `PROCESS-NAME` rule) or `tool-*.exe` (wildcard regex).
  - **Advanced regular expressions:** Prefix a pattern with `regex:` (e.g., `regex:(?i)^D:[\\/]Apps[\\/]Tool-v\d+[\\/].+$`). Validated for RE2 syntax and comma-free compatibility before saving.
- **Ordered policies and rules:** Reorder both policies and rules with **`↑` / `↓`** buttons or real-time **`⋮⋮`** drag handles (with live floating preview and drop placeholder). The policy at **`#1 · Default`** serves as the default fallback policy. Generated rules are prioritized by specificity: **exact `.exe` > wildcard `.exe` > process name > exact folder (deeper first) > wildcard folder > custom regex**.
- **Direct connections for unmatched traffic:** Traffic that does not match a selected rule follows `MATCH,DIRECT`. If the **Global Direct DNS** setting is empty, DNS follows Windows' system DNS (`system`); you can also specify custom DNS servers.
- **Live connection monitoring, sorting, customizable columns, and quick rule additions:** Filter active connections by all traffic, proxied traffic, or a specific policy. Column headers support 3-state click sorting (persisted across the 2-second auto-refresh; **Traffic** defaults to descending total bytes), **drag-to-reorder**, and **drag-to-resize** widths (saved in `localStorage`, with a **Reset Columns** button). Add missing paths with **`+ Add This Folder`** or **`+ This Executable Only`**.
- **Loop prevention and process lifecycle management:** LAN and loopback networks (as well as public upstream IPv4 addresses) are excluded from TUN routing by default. The launcher also excludes its own process, uses a Windows `JobObject` with `KILL_ON_JOB_CLOSE` to manage the Mihomo subprocess, and enforces single-instance operation with a mutex.
- **Lightweight, responsive web UI:**
  - **Light**, **dark**, and **follow system** appearance modes, including first-render flash prevention and live response to system theme changes.
  - **Collapsible sections:** All 4 dashboard cards can be collapsed/expanded individually (state persisted in `localStorage`) while keeping summary count/status badges visible.
  - Large, readable typography; a **two-column dashboard** on wide screens (`≥ 1360px`) and an adaptive **portrait/card layout** on narrow screens (`≤ 820px`), without horizontal scrolling.
  - **Launch at Logon** (creates a `HighestAvailable` Windows Task Scheduler entry with `--no-browser` for UAC-free silent tray startup), **Auto-start Proxy on Launch**, and **Test Connection** (including SOCKS5 handshake and authentication checks) controls in the header.
- **Port conflict handling:** Configure the panel, core API, and local DNS ports independently in `config/launcher.ini`. Setting a port to `0`, or encountering an occupied port, triggers automatic selection of an available port.

---

## How It Works

```text
                                  ┌── Matching folder or executable ──→ Selected policy (SOCKS5 / HTTP)
                                  │                                      └── Upstream proxy resolves domains and forwards traffic
Windows application traffic ──→ TUN ┤   (Optionally block UDP 443 to encourage QUIC → TCP fallback)
    (Wintun adapter)               │
                                  └── No matching rule ──→ MATCH,DIRECT ──→ System/custom direct DNS
                                                                                 └── Direct network connection
```

- **Applications matching a proxy rule:** DNS resolution is handled upstream using `Fake-IP` and `sniffer` instead of sending those requests through a potentially poisoned local DNS path.
- **Applications without a matching rule:** Resolve actual IP addresses through `system` (or configured direct DNS servers), and connect directly through the machine's network adapter.
- **Stopping the proxy or exiting:** The virtual adapter is removed and normal system networking is restored.

---

## Project Structure

```text
Mihomo-App-Router/
├── mihomo-app-router.exe   # Lightweight tray launcher (built from src/)
├── README.md               # Chinese documentation
├── README.en.md            # English documentation
├── LICENSE                 # GPL-3.0 license
├── THIRD_PARTY_LICENSES.txt  # Third-party notices for bundled distributions
├── config/                 # Configuration directory (personal files generated at runtime)
│   ├── launcher.ini        # Default launcher port configuration (safe to commit)
│   ├── settings.json       # Personal policies and folder rules (gitignored)
│   └── mihomo.yaml         # Generated whenever the core starts (gitignored)
├── core/                   # Core and virtual adapter driver (supply separately for lite builds)
│   ├── mihomo.exe          # Official Mihomo core
│   └── wintun.dll          # Official Wintun driver (amd64)
├── icons/                  # Light and dark application icons
│   ├── icon-light.svg      # Light-theme icon (primary)
│   ├── icon-dark.svg       # Dark-theme icon
│   └── app.ico             # Multi-size Windows icon (16/32/48/256px; embedded in the .exe)
└── src/                    # Go and frontend source
    ├── build.ps1           # Generate resources, test, and compile
    ├── go.mod              # No third-party Go dependencies
    ├── *.go
    ├── assets/             # Theme-specific tray PNGs (embedded in the executable)
    ├── cmd/icosyso/        # Pure-Go .ico → .syso resource packer
    └── web/index.html      # Embedded, single-file web configuration panel
```

> The application prefers the `core/` and `config/` directories, but also supports the older flat layout with `mihomo.exe`, `wintun.dll`, `settings.json`, and `launcher.ini` in the project root.

---

## Quick Start

### Option 1: Ready-to-use distribution (recommended)

Go to the project's [Releases](https://github.com/shanghyhz/mihomo-app-router/releases) page and download **`mihomo-app-router-full-windows-amd64.zip`**. This archive is assembled by GitHub Actions with the official `mihomo.exe` and `wintun.dll` included. Extract the entire archive to a directory of your choice, then double-click **`mihomo-app-router.exe`**.

### Option 2: Lite distribution or source build (bring your own core)

If you downloaded **`mihomo-app-router-lite-windows-amd64.zip`**, or built the launcher yourself, obtain these two components from their official sources and place them in `core/`:

1. **Mihomo core:** Download `mihomo-windows-amd64-*.zip` from [MetaCubeX/mihomo Releases](https://github.com/MetaCubeX/mihomo/releases), extract the executable, rename it to `mihomo.exe`, and save it as `core/mihomo.exe`.
2. **Wintun driver:** Download the latest archive from the [official Wintun website](https://www.wintun.net/), then extract `bin/amd64/wintun.dll` to `core/wintun.dll`.

### Launch and Configure

1. Double-click `mihomo-app-router.exe`. Creating a Wintun virtual network adapter requires administrator privileges, so approve the Windows **User Account Control (UAC)** prompt.
2. The configuration panel opens automatically in your default browser. You can reopen it by **left-clicking the system tray icon**; **right-click** the tray icon to start, stop, restart, or exit.
3. Under **Upstream Proxy Policies**, enter an upstream server address and port (for example, a LAN proxy or local client's listening port). Use **Test Connection** to verify the handshake, then save.
4. Under **Proxy Folders / Individual Executables**, choose **`+ Select Folder`** or **`+ Select .exe`** (dialogs open on top of the browser on your active monitor), or enter a wildcard pattern (e.g., `C:\Apps\DemoApp\app-*`), bare process name (`DemoApp.exe`), or `regex:` expression, then bind it to the appropriate policy.
5. Click **Start Proxy** in the upper-right corner. The tray icon adapts to the Windows taskbar's light or dark theme and shows a **green status indicator** while the proxy is running.

> UI labels above are English descriptions of the controls; the application interface may display them in Chinese.

---

## Configuration Reference

### Launcher Ports: `config/launcher.ini`

If another application uses one of the default ports, edit `config/launcher.ini` in a text editor and restart the launcher:

```ini
# Set a port to 0 to allocate an available port automatically on startup.
ui_port=17891
controller_port=19090
dns_port=1053
```

If a specified port is already taken, an available local port is automatically selected instead. The currently bound ports appear beneath the **Global Direct DNS** card.

### Transport Options (Per Policy)

| Option | Description |
| :--- | :--- |
| **Enable UDP (SOCKS5)** | Allow UDP forwarding through SOCKS5, for example for online games or voice applications. Applies only to SOCKS5 policies. |
| **Block UDP 443 (QUIC → TCP Fallback)** | Block QUIC/HTTP3 traffic on UDP port 443 so clients can fall back to TCP 443 (HTTPS). **UDP traffic on other ports is unaffected.** |

### Global Direct DNS & Fake-IP Filter

- **Empty (default):** Generated `nameserver`, `direct-nameserver`, and `proxy-server-nameserver` settings use `system`, following the Windows network adapter's DNS configuration. `default-nameserver` retains IP-address-only bootstrap resolvers.
- **Custom:** Enter one or more comma-separated DNS server addresses. Domains used by applications that do not match a proxy rule will resolve through these servers.
- **Fake-IP persistence and DNS cache flush:** `profile.store-fake-ip: true` is enabled by default (stored in `config/cache.db`), and stopping or restarting the core automatically flushes the Windows DNS resolver cache to reduce stale Fake-IP issues.
- **Fake-IP filter list:** Ships with built-in exclusions for LAN, NTP, STUN, and common domestic music/streaming domains (viewable in a collapsible panel). You can append custom domains in the **Custom Fake-IP Filter** box (one per line or comma-separated) to return real IPs directly; entries are deduplicated case-insensitively on save.
- **Important:** When using `system`, make sure your physical network adapter's DNS does not point to `127.0.0.1`; otherwise, a DNS loop may occur.

### Command-Line Options

| Option | Description |
| :--- | :--- |
| `--no-elevate` | Do not automatically request UAC elevation (useful only for debugging the interface). |
| `--no-tray` | Run without a system tray icon (exit with Ctrl+C in the terminal). |
| `--no-browser` | Do not open the browser automatically at startup. |
| `--ui-port <port>` | Temporarily override the UI port in `config/launcher.ini`. |
| `--auto-start` | Start the Mihomo core automatically after launcher startup. |

---

## Building from Source

**Requirements:** Go 1.22+ and Windows 10/11 (amd64). No third-party Go dependencies, `CGO`, or `gcc` are required.

```powershell
# Option 1: Build script (runs go vet and unit tests, then produces ..\mihomo-app-router.exe)
powershell -ExecutionPolicy Bypass -File .\src\build.ps1

# Option 2: Manual build
cd .\src
$env:CGO_ENABLED="0"
go run ./cmd/icosyso -ico ..\icons\app.ico -out rsrc_windows_amd64.syso
go vet ./...
go test -v ./...
go build -ldflags "-H=windowsgui -s -w" -o ..\mihomo-app-router.exe .
```

The repository also includes a [GitHub Actions release workflow](.github/workflows/release.yml). Code pushes trigger tests and builds. Pushing a `v*` tag downloads the latest official `mihomo.exe` and `wintun.dll` and packages two release archives: **`full`** (ready to use) and **`lite`** (launcher only).

---

## Frequently Asked Questions

### 1. Can I use this alongside Clash (Clash Verge, Mihomo Party, Clash for Windows, etc.)?

**Yes, you can chain them together—but do not enable TUN mode in both applications at the same time.**

- **Recommended setup:** Disable **TUN mode** in the existing Clash client (and preferably its system proxy setting, so unmatched applications truly connect directly). Leave the client's local proxy listener running—for example, `127.0.0.1:7890`—and configure that listener as an **Upstream Proxy Policy** in Mihomo App Router.
  - This launcher normally uses `17891` (UI), `19090` (controller API), and `1053` (local DNS), rather than Clash's typical ports. Conflicts are handled by choosing available ports automatically.
  - Mihomo is managed separately using a `JobObject`, and this tool maintains its own configuration directory. Exiting the launcher does not terminate the other Clash client or change its configuration or the Windows system proxy settings.
  - `127.0.0.0/8` and common LAN subnets are excluded from TUN routing by default, preventing loops when connecting to a local Clash listener.
- **Do not run two TUN instances simultaneously:** Once Mihomo App Router starts its proxy, Wintun handles the default route, port `53` DNS interception, and the `198.18.0.1/16` Fake-IP range. Another client running TUN simultaneously may compete over routes and DNS interception, causing connectivity failures, incorrect resolution, or routing loops.
- **Two additional precautions:**
  1. **Do not add the Clash client's own installation directory to your proxied folders.** Doing so can route the upstream proxy's outbound traffic back into itself. Without a matching rule, that traffic uses `MATCH,DIRECT`.
  2. If another proxy application has set the physical adapter's DNS to `127.0.0.1`, leaving **Global Direct DNS** empty (`system`) may create a local DNS loop. Restore automatic DNS on the physical adapter, or enter explicit direct DNS servers in the panel.

### 2. Why are some requests not proxied after I add the application's main folder?

Some applications launch helper executables outside their installation directory, such as programs under a user-data or system-tools folder. Open **Live Connections**, find the executable's path, and select **`+ Add This Folder`** to add the missing rule.

### 3. Why are administrator privileges required?

Creating a Wintun virtual network adapter and configuring routes automatically require elevated permissions on Windows. The application does not change the Windows system proxy setting, and the virtual adapter is removed when the launcher exits.

### 4. What if my antivirus flags the executable?

Unsigned utilities compiled with Go that elevate privileges or launch subprocesses can occasionally trigger false positives. You can inspect the source in `src/` (which has no external Go dependencies) and compile it yourself using `src/build.ps1`.

### 5. Does it support macOS or Linux?

Not currently. The tray icon, native folder picker, privilege escalation, and `JobObject` process management are implemented using Windows APIs.

---

## Security Notes

- The local web configuration panel binds only to `127.0.0.1`; it is not exposed to the LAN or internet.
- All `POST` endpoints validate the `Origin` header to protect against cross-site request forgery (CSRF).
- The Mihomo `external-controller` receives a new random 128-bit `secret` on every launch.
- Personal settings are stored in `config/settings.json`, which is listed in `.gitignore` to help prevent accidental commits of sensitive information.

---

## License and Acknowledgments

- The architecture, source code, and documentation were developed collaboratively by the author and Google Antigravity.
- This project's source code is licensed under the [GNU General Public License v3.0 (GPL-3.0)](LICENSE).
- Third-party binary files are not committed to the source repository. The ready-to-use `full` release bundles these unmodified official components; see [THIRD_PARTY_LICENSES.txt](THIRD_PARTY_LICENSES.txt) for attribution and license details:
  - [MetaCubeX/mihomo](https://github.com/MetaCubeX/mihomo) (GPL-3.0)
  - [Wintun](https://www.wintun.net/) (GPL-2.0)

## Disclaimer

This project is a minimal utility originally built for personal use and shared **AS IS**, without any express or implied warranty. Comply with applicable local laws, regulations, and the terms of service of the software you use, and use network tools responsibly and lawfully.
