<div align="center">

# ⚡ QuickMedia

**Go 1.24+ 单二进制 · 零外部依赖 · 全栈多协议流媒体平台**

*集 流媒体内核 (`quickmedia`) · 浏览器 WASM 播放器 (`qmwasm`) · 多集群管控平台 (`qmconsole`) · 一键部署工具 (`qm`) 于一体*

<p>
  <a href="https://github.com/yejinlei/QuickMedia/releases"><img src="https://img.shields.io/github/v/release/yejinlei/QuickMedia?style=flat-square&color=38bdf8&label=Release" alt="Release" /></a>
  <img src="https://img.shields.io/badge/Go-1.24+-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Go 1.24+" />
  <img src="https://img.shields.io/badge/Vue-3.5-4FC08D?style=flat-square&logo=vue.js&logoColor=white" alt="Vue 3" />
  <img src="https://img.shields.io/badge/WASM-js%2Fwasm-654FF0?style=flat-square&logo=webassembly&logoColor=white" alt="WASM" />
  <img src="https://img.shields.io/badge/CGO-0%20Zero%20Deps-34d399?style=flat-square" alt="Zero Deps" />
  <a href="https://github.com/yejinlei/QuickMedia/blob/main/LICENSE"><img src="https://img.shields.io/badge/License-Apache--2.0-818cf8?style=flat-square" alt="License" /></a>
</p>

<p>
  <a href="https://yejinlei.github.io/QuickMedia/"><strong>🌐 官方网站</strong></a> ·
  <a href="https://yejinlei.github.io/QuickMedia/demo.html"><strong>🎬 在线播放 Demo</strong></a> ·
  <a href="https://yejinlei.github.io/QuickMedia/qmwasm.html"><strong>🧩 qmwasm 实验室</strong></a> ·
  <a href="https://yejinlei.github.io/QuickMedia/user-manual.html"><strong>📖 用户手册</strong></a> ·
  <a href="https://yejinlei.github.io/QuickMedia/architecture.html"><strong>📐 架构手册</strong></a> ·
  <a href="https://yejinlei.github.io/QuickMedia/deploy.html"><strong>🚀 部署工具 (qm)</strong></a> ·
  <a href="https://yejinlei.github.io/agent-media/"><strong>📚 音视频本体论</strong></a>
</p>

</div>

---

## 📊 性能基线

<div align="center">

| 500 路并发零拷贝扇出 | 广电 MPEG-TS 透传 | 跨节点二进制 Unit 级联 | 新增协议 / Codec 内核改动 |
| :---: | :---: | :---: | :---: |
| **`193K fps`** | **`0 B/op`** | **`> 1 GB/s`** | **`0 行`** (`archgate.sh` 强制门禁) |

</div>

---

## 🧭 架构全景

```mermaid
flowchart LR
  subgraph IN["接入层 Ingest"]
    I1["RTSP/S · RTMP/S (Enhanced)"]
    I2["WebRTC WHIP · SRT · RIST"]
    I3["MPEG-TS UDP · Raw RTP · GB/T 28181"]
  end

  subgraph CORE["QuickMedia 核心 (L0–L5 协议无关内核)"]
    K["memory 对象池 · stream.Unit · path.Manager"]
    C["Peer Mesh 集群 · Singleflight 级联回源"]
    R["MP4 录像点播 · KeyTap 截图 · SceneCut 场景切分"]
  end

  subgraph OUT["分发与生态 Egress"]
    O1["WebRTC WHEP · WS/HTTP-FLV · WS/HTTP-TS"]
    O2["HLS / LL-HLS · MPEG-DASH · HTTP-fMP4 · MoQ"]
    O3["🧩 qmwasm (Go WASM + WebCodecs)"]
    O4["🎛️ qmconsole (Vue 3 + Go) · 🚀 qm + node_exporter"]
  end

  IN --> CORE --> OUT
```

---

## 🧩 四大核心生态组件

| 组件 | 形态 | 核心定位 | 在线文档 / 体验 |
| :--- | :--- | :--- | :--- |
| **`quickmedia`** | `Go` 单二进制 | 多协议流媒体内核、Peer Mesh 无中心集群、MP4 录像与场景切分、热更新安全与磁盘配额 | [🎬 播放 Demo](https://yejinlei.github.io/QuickMedia/demo.html) · [📖 用户手册](https://yejinlei.github.io/QuickMedia/user-manual.html) · [📐 架构手册](https://yejinlei.github.io/QuickMedia/architecture.html) |
| **`qmconsole`** | `Vue 3` + `Go` 单二进制 | 多集群流媒体管控平台（`go:embed` 内嵌前端，支持 **SQLite / MySQL / TiDB**），含 1/4/9 宫格分屏墙、WHIP 推流、RBAC/审计与 `node_exporter` 主机监控 | [📖 使用手册](https://yejinlei.github.io/QuickMedia/qmconsole-user.html) · [📐 架构手册](https://yejinlei.github.io/QuickMedia/qmconsole-arch.html) |
| **`qmwasm`** | `Go js/wasm` | 浏览器内解复用 / 无损转封装 / H.264 & H.265 裸流探测引擎，结合 MSE / WebCodecs GPU 硬件解码 | [🧪 在线 Demo](https://yejinlei.github.io/QuickMedia/qmwasm.html) · [📐 架构手册](https://yejinlei.github.io/QuickMedia/qmwasm-arch.html) |
| **`qm`** | `Go` SSH 编排工具 | 一键安装、升级与全生命周期托管 `quickmedia`、`qmconsole`、`caddy` (HTTPS/WSS 网关)、`prometheus`、`grafana`、`node_exporter` | [🚀 部署手册](https://yejinlei.github.io/QuickMedia/deploy.html) |
| **`qm-mcp` & `qm-vision`** | `Go` AI / CV 边车 | 标准 **MCP Server**（让多模态 AI Agent 直接看实时画面、管流与集群排空）+ **视觉巡检 Worker**（黑屏/遮挡检测 + OpenAI-Compatible VLM 推理 + 自动触发事件录像） | `cmd/qm-mcp/` · `cmd/qm-vision/` |

---

## 📡 协议与编解码支持矩阵

| 维度 | 支持清单 |
| :--- | :--- |
| **推流 / 拉流接入** | `RTSP / RTSPS` · `RTMP / RTMPS` · `Enhanced-RTMP (H.265/AV1)` · `WebRTC WHIP` · `SRT (Listener/Caller)` · `RIST (TR-06-1)` · `MPEG-TS (UDP/组播/透传)` · `Raw RTP` · `GB/T 28181 (SIP)` · `原生持久拉流 (/api/v1/pulls)` |
| **Web / 终端分发** | `WebRTC WHEP` · `HTTP-FLV / WS-FLV` · `HTTP-TS / WS-TS` · `HTTP-fMP4` · `HLS / LL-HLS` · `MPEG-DASH (CMAF)` · `MoQ (/moq)` · `RTSP / RTMP / SRT` |
| **视频 / 音频编码** | 视频：`H.264 (AVC)` · `H.265 (HEVC)` · `AV1` ｜ 音频：`AAC` · `Opus` · `G.711 (PCMA/PCMU)` · 实时流级 `AAC → Opus` 转码 |
| **录像 / 运维治理** | 标准 faststart `MP4` 录像与 Range Seek 点播 (`/vod/`) · `KeyTap` 零阻塞实时 JPEG 截图 (`/api/v1/snap`) · 零重编码场景切分 (`/api/v1/scenecut`) · 磁盘配额 (`/api/v1/quota`) · 热更新 `IP/CIDR + Token` 安全引擎 · `Prometheus + Grafana + node_exporter` |

---

## 🚀 30 秒极速上手

### 方式一：使用 `qm` 一键部署全栈组件（推荐）

```bash
# 1. 本机安装部署工具 qm
curl -fsSL https://raw.githubusercontent.com/yejinlei/quickmedia/main/install.sh | bash

# 2. SSH 一键部署媒体服务器、管控平台与主机监控 (node_exporter)
qm component install quickmedia    -host 10.0.0.11
qm component install qmconsole     -host 10.0.0.11 -listen-port 8090
qm component install node_exporter -host 10.0.0.11

# 3. 多节点集群编排
qm cluster template > topology.yaml
qm cluster deploy -f topology.yaml
qm cluster status -f topology.yaml
```

### 方式二：本机源码编译运行

```bash
# 编译并启动媒体服务器 (RTSP :8554 / RTMP :1935 / HTTP :8080)
go build -o quickmedia ./cmd/quickmedia && ./quickmedia
```

<details>
<summary><strong>🎛️ 启动管控平台 (qmconsole) — 支持 SQLite / MySQL / TiDB</strong></summary>

```bash
# 1. 构建 Vue 3 前端（自动输出至 console/api/dist 供 go:embed 打包）
cd console/web && npm install && npm run build

# 2. 编译纯 Go 单二进制（CGO_ENABLED=0，跨平台零依赖）
cd .. && GOWORK=off CGO_ENABLED=0 go build -o qmconsole .

# 3. 启动（默认 SQLite；也可切 MySQL 8 / TiDB）
./qmconsole -http :8090 -default-node http://127.0.0.1:8080
# ./qmconsole -db-driver mysql -db-dsn "root:pass@tcp(127.0.0.1:4000)/qm_console?parseTime=true"
```

</details>

<details>
<summary><strong>🧪 运行全量测试与架构分层门禁</strong></summary>

```bash
go test ./...
bash tools/lint/archgate.sh
```

</details>

---

<div align="center">

**Apache-2.0 License** · Made with Go, Vue 3 & WebAssembly

</div>
