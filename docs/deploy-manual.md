# QuickMedia 一键部署手册（qm）

`qm` 是 QuickMedia 官方轻量级部署与运维管理工具，`install.sh` 负责本机安装 `qm`，随后即可通过 SSH 一键部署单机组件或多节点集群。

## 组件部署拓扑图

```mermaid
flowchart TB
  OPS["🚀 运维本机 · qm CLI<br/>SSH 一键安装 / 升级 / 集群编排"]

  subgraph CLIENT["浏览器与终端侧"]
    WASM["🧩 qmwasm Web 播放器<br/>Go js/wasm 解复用 · MSE / WebCodecs 硬解"]
  end

  subgraph GW["入口网关层"]
    CADDY["🔒 caddy 网关<br/>自动 HTTPS / WSS (:443 / :8443)"]
  end

  subgraph CTRL["管控层"]
    CONSOLE["🎛️ qmconsole (:8090)<br/>Vue 3 + Go 多集群管控平台"]
    DB[("SQLite / MySQL / TiDB")]
    CONSOLE --> DB
  end

  subgraph MEDIA["流媒体集群 (无中心 Peer Mesh)"]
    QM1["📡 quickmedia Node A<br/>HTTP :8080 · RTSP :8554 · RTMP :1935 · SRT :9000"]
    QM2["📡 quickmedia Node B<br/>HTTP :8080 · RTSP :8554 · RTMP :1935 · SRT :9000"]
    QM1 <-->|"HTTP 心跳 & 按需级联回源"| QM2
  end

  subgraph OBS["可观测栈"]
    NE["📊 node_exporter (:9100)<br/>主机 CPU / 内存 / 磁盘 / 网卡"]
    PROM["📈 prometheus (:9090)<br/>指标采集"]
    GRAF["📉 grafana (:3000)<br/>内置 QuickMedia 仪表盘"]
    PROM --> GRAF
  end

  OPS -.->|"qm component / cluster deploy"| GW
  OPS -.->|"SSH 部署托管"| CTRL
  OPS -.->|"SSH 部署托管"| MEDIA
  OPS -.->|"SSH 部署托管"| OBS

  WASM -->|"HTTPS / WSS 播放 & 管控访问"| CADDY
  CADDY -->|"反代管控 UI & API"| CONSOLE
  CADDY -->|"反代 FLV / TS / HLS / DASH / WHEP"| MEDIA
  CONSOLE -->|"多节点纳管 & 代理"| MEDIA
  CONSOLE -.->|"主机资源采集"| NE
  PROM -->|"业务 /metrics"| MEDIA
  PROM -->|"主机 /metrics"| NE

  classDef ops fill:#0e7490,stroke:#22d3ee,color:#fff,stroke-width:2px
  classDef client fill:#5b21b6,stroke:#a78bfa,color:#fff,stroke-width:2px
  classDef gw fill:#b45309,stroke:#fbbf24,color:#fff,stroke-width:2px
  classDef ctrl fill:#3730a3,stroke:#818cf8,color:#fff,stroke-width:2px
  classDef media fill:#0369a1,stroke:#38bdf8,color:#fff,stroke-width:2px
  classDef obs fill:#047857,stroke:#34d399,color:#fff,stroke-width:2px
  classDef db fill:#1e293b,stroke:#94a3b8,color:#e2e8f0,stroke-width:1.5px

  class OPS ops
  class WASM client
  class CADDY gw
  class CONSOLE ctrl
  class QM1,QM2 media
  class NE,PROM,GRAF obs
  class DB db
```

## 模型总览

```
第 1 步  本机安装 qm
        curl -fsSL .../install.sh | bash

第 2 步  qm 通过 SSH 部署到远端
        qm component install <name> -host <ip>     # 单机单组件
        qm cluster deploy -f topology.yaml         # 多节点集群

配套     qm cluster template > topology.yaml       # 生成部署模板
```

QuickMedia 集群采用无中心对等互联架构，节点通过 `-cluster-peers` 自动发现与级联回源，`qm cluster deploy` 仅需逐节点分发二进制、下发配置并注册 systemd 服务，极其轻量。

## 第 1 段：安装 qm

```bash
curl -fsSL \
  https://raw.githubusercontent.com/yejinlei/quickmedia/main/install.sh \
  | bash
```

安装位置：

- macOS / Linux：`~/.local/bin/qm`
- Windows（Git Bash）：`%USERPROFILE%\bin\qm.exe`

环境变量覆盖：

| 变量 | 默认 | 说明 |
|------|------|------|
| `QM_VERSION` | `latest` | 安装的 release 标签 |
| `QM_BIN_DIR` | 平台默认 | 覆盖安装目录 |
| `QM_REPO` | `yejinlei/quickmedia` | 覆盖 GitHub 仓库 |

验证：

```bash
qm version
qm help
```

自更新：

```bash
qm self-update
```

## 第 2 步：组件与集群

### 单机安装任意组件

任何注册组件都可独立安装，媒体服务、管控平台、HTTPS 网关与可观测组件平级管理（注意 Go `flag` 参数写在子命令 `install` 之前）：

```bash
qm component -host 10.0.0.11 -user root -ssh-key ~/.ssh/id_ed25519 install quickmedia
qm component -host 10.0.0.11 -listen-port 8090 install qmconsole
qm component -host 10.0.0.11 install caddy
qm component -host 10.0.0.11 install prometheus
qm component -host 10.0.0.11 install grafana
qm component -host 10.0.0.11 install node_exporter
```

组件注册表（`qm component install` 可用的名称）：

| 组件 | 来源 | 说明 |
|------|------|------|
| `quickmedia` | 本项目 GitHub release | 媒体服务二进制 |
| `qmconsole` | 本项目 GitHub release | Vue 3 + Go 多集群管控平台（支持 SQLite / MySQL / TiDB） |
| `caddy` | caddyserver/caddy | 自动 HTTPS / WSS 反向代理网关（一键解决浏览器 Mixed Content 与 WebRTC 推流 HTTPS 要求） |
| `qm-vision` | 本项目 GitHub release | 机器视觉巡检（黑屏/遮挡检测）& OpenAI-Compatible VLM 推理 Worker |
| `qm-mcp` | 本项目 GitHub release | 标准多模态 MCP Server（供 AI Agent 直接看实时画面、管流与排空节点） |
| `prometheus` | prometheus/prometheus | 抓取各节点 `/metrics` |
| `grafana` | dl.grafana.com | 内置 QuickMedia 仪表盘 |
| `node_exporter` | prometheus/node_exporter | 主机指标 |

自定义安装与配置（以下参数均可选）：

```bash
# 把 prometheus 装到自定义目录，改用自定义端口
qm component install prometheus -host 10.0.0.11 \
  -install-dir /opt/prometheus -config-dir /etc/prometheus \
  -data-dir /var/lib/prometheus -listen-port 9191

# 用自定义配置覆盖 qm 生成的 prometheus.yml
qm component install prometheus -host 10.0.0.11 -config ./my-prometheus.yml
```

| flag | 默认 | 说明 |
|------|------|------|
| `-install-dir` | 组件默认 | 覆盖二进制目录 |
| `-config-dir` | `/etc/quickmedia` | 覆盖配置目录 |
| `-data-dir` | `/var/lib/quickmedia` | 覆盖数据目录 |
| `-listen-port` | 组件默认 | 覆盖监听端口 |
| `-config <file>` | 生成的配置 | 用文件内容替换生成配置 |

生命周期管理（启动 / 停止 / 重启 / 状态 / 升级 / 列表 / 卸载）：

```bash
qm component -host 10.0.0.11 status    qmconsole
qm component -host 10.0.0.11 restart   qmconsole
qm component -host 10.0.0.11 stop      qmconsole
qm component -host 10.0.0.11 start     qmconsole
qm component -host 10.0.0.11 upgrade   quickmedia
qm component -host 10.0.0.11 list
qm component -host 10.0.0.11 uninstall prometheus
```

### 自动 HTTPS / WSS 网关（`caddy`）

安装 `caddy` 后默认监听 `:8443` 并自动反代本机 `quickmedia (:8080)` 与 `qmconsole (:8090)`。生产环境绑定域名自动申请免费 Let's Encrypt 证书只需传入自定义 `Caddyfile`：

```bash
qm component -host 10.0.0.11 -config ./Caddyfile install caddy
```

示例 `Caddyfile`：

```caddyfile
media.yourdomain.com {
    reverse_proxy 127.0.0.1:8080
}
console.yourdomain.com {
    reverse_proxy 127.0.0.1:8090
}
```

### 生成部署模板

`qm cluster template` 可输出一份可直接编辑的拓扑骨架（含两个示例节点、可观测栈与 `components` 段），改好后再部署：

```bash
qm cluster template > topology.yaml
# 编辑 topology.yaml（节点、端口、组件覆盖）
qm cluster deploy -f topology.yaml
```

### 多节点集群

拓扑文件示例见 `deploy/topology.example.yaml`。

```bash
qm cluster deploy -f topology.yaml            # 部署全部节点 + 可选可观测栈
qm cluster status -f topology.yaml            # 每节点 systemd 活跃状态
qm cluster start  -f topology.yaml            # 启动全部节点
qm cluster stop   -f topology.yaml            # 停止全部节点
qm cluster destroy -f topology.yaml           # 卸载全部节点
```

拓扑文件字段（`deploy/topology.example.yaml` 为完整示例）：

| 字段 | 默认 | 说明 |
|------|------|------|
| `version` | `latest` | 安装的 quickmedia 版本 |
| `user` | `root` | SSH 用户（可被节点覆盖） |
| `ssh_key` | 无 | SSH 私钥路径（可被节点覆盖） |
| `installs[].host` | 必填 | 节点地址 |
| `installs[].node_id` | 无 | 节点集群标识 |
| `installs[].http_addr` | `:8080` | HTTP 监听（Prometheus 抓取地址） |
| `installs[].rtsp_addr` / `rtmp_addr` / `srt_addr` | 各自默认 | 媒体监听 |
| `installs[].cluster_peers` | 无 | 对等节点地址列表 |
| `installs[].low_latency` | `false` | 开启 LL-HLS |
| `installs[].fmp4` | `false` | 开启 fMP4 HLS（H.265 需要） |
| `observability.prometheus/grafana/node_exporter` | `false` | 启用对应可观测组件 |
| `observability.data_dir` | `/var/lib/quickmedia/observability` | 可观测数据目录 |
| `components.<id>.install_dir` | 组件默认 | 覆盖组件二进制目录 |
| `components.<id>.config_dir` | 组件默认 | 覆盖组件配置目录 |
| `components.<id>.data_dir` | 组件默认 | 覆盖组件数据目录 |
| `components.<id>.port` | 组件默认 | 覆盖组件监听端口 |
| `components.<id>.version` | 组件默认 | 固定组件版本 |
| `components.<id>.config` | 生成的配置 | 替换生成的配置文件 |

`components` 段按组件 ID（`quickmedia` / `qmconsole` / `prometheus` / `grafana` / `node_exporter`）逐项覆盖，未写出的项保持组件默认，一处集中管理每个组件的安装与配置。

### 连接参数

所有 SSH 连接支持以下 flag（组件与集群子命令共用）：

| flag | 默认 | 说明 |
|------|------|------|
| `-host` | 必填 | 目标主机 |
| `-port` | `22` | SSH 端口 |
| `-user` | `root` | SSH 用户 |
| `-ssh-key` | `~/.ssh/id_ed25519` | 私钥路径（有则优先） |
| `-password` | 无 | 密码认证（无 `-ssh-key` 时使用） |
| `-insecure` | `false` | 跳过 host key 校验（不推荐） |

### 下载加速

`qm` 在目标机上自动探测多个 GitHub 镜像（ghfast / gh-proxy / ghproxy / mirror.ghproxy）的延迟，按最快优先下载 release 资产，无需人工指定。镜像列表在目标机缓存 24 小时，后续组件安装零探测；直连 GitHub CDN 仅在镜像全部失败时兜底。

## 发布接线

`qm` 与 `quickmedia` 由同一个 GitHub Actions（`.github/workflows/release.yml`）在 tag 触发时构建并发布，产物命名 `qm-<GOOS>-<GOARCH>` 与 `quickmedia-<GOOS>-<GOARCH>`。`install.sh` 按当前平台匹配资产名，因此新 tag 发布后 `curl | bash` 自动取到对应平台的 qm。

## 架构约束

- `cmd/qm` 不 import kernel / adapters / container，与媒体服务解耦，可独立演进。
- 组件安装统一走 `cmd/qm/components.go` 的注册表，可观测组件因此是一等公民。
- 组件的 `Setup` / `Unit` 一律从 `ComponentContext` 取路径，不写死目录，因此拓扑与 CLI 的自定义参数才能真正生效。
- `qm cluster template` 生成的模板本身必须是可解析的合法拓扑（有测试守护），保证 `template > topology.yaml && deploy -f` 直接可用。
