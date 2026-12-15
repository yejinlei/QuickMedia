# QuickMedia

高性能、易扩展的 Go 1.24+ 单二进制多协议流媒体服务器及全栈生态，专为**浏览器超低延迟播放**、**广电弱网传输**与**多节点集群管控**打造。

🌐 **在线主页与文档**：https://yejinlei.github.io/QuickMedia/

---

## 生态组件

| 组件 | 目录 | 说明 | 在线文档 / Demo |
| :--- | :--- | :--- | :--- |
| **媒体服务器 (`quickmedia`)** | `cmd/quickmedia/` | 单二进制多协议流媒体核心，零外部依赖 | [用户手册](https://yejinlei.github.io/QuickMedia/user-manual.html) · [架构手册](https://yejinlei.github.io/QuickMedia/architecture.html) · [播放 Demo](https://yejinlei.github.io/QuickMedia/demo.html) |
| **Web 播放器 (`qmwasm`)** | `qmwasm/` | Go `js/wasm` 浏览器内解复用/转封装/探测引擎 + MSE/WebCodecs 渲染 | [架构手册](https://yejinlei.github.io/QuickMedia/qmwasm-arch.html) · [在线 Demo](https://yejinlei.github.io/QuickMedia/qmwasm.html) |
| **管控平台 (`qmconsole`)** | `console/` | Vue 3 + Go 单二进制多集群管控平台，支持 SQLite / MySQL / TiDB | [架构手册](https://yejinlei.github.io/QuickMedia/qmconsole-arch.html) · [使用手册](https://yejinlei.github.io/QuickMedia/qmconsole-user.html) |
| **部署工具 (`qm`)** | `cmd/qm/` | 轻量 SSH 一键安装与集群编排工具（托管媒体服务、管控平台与可观测栈） | [部署手册](https://yejinlei.github.io/QuickMedia/deploy.html) |

---

## 核心能力

- **全栈协议支持**：
  - 接入：RTSP / RTSPS、RTMP / RTMPS（含 Enhanced-RTMP H.265/AV1）、WebRTC WHIP、SRT（Listener/Caller）、RIST（TR-06-1 NACK）、MPEG-TS（UDP 单播/组播/零解封装透传）、Raw RTP、GB/T 28181（SIP REGISTER/INVITE + PS/RTP）、原生持久拉流（`/api/v1/pulls`）。
  - 分发：WebRTC WHEP、HTTP-FLV / WS-FLV、HTTP-TS / WS-TS、HTTP-fMP4、HLS / LL-HLS、MPEG-DASH (CMAF)、MoQ (`/moq`)、RTSP / RTMP / SRT。
- **编解码与媒体处理**：H.264、H.265 (HEVC)、AV1、AAC、Opus、G.711 (PCMA/PCMU)；标准 faststart MP4 录像与 Range Seek 点播 (`/vod/`)、KeyTap 零阻塞实时 JPEG 截图 (`/api/v1/snap`)、零重编码场景切分 (`/api/v1/scenecut`)、非标时间戳容错。
- **多实例横向扩展**：内置无中心 Peer Mesh 集群 + 可插拔 Directory 接口，支持任意节点推流、边缘按需级联回源（Singleflight 防雪崩、多源 Failover、防环路、空闲自动回收）。
- **安全与可观测**：热更新 IP/CIDR 黑白名单与推拉流 Token（`-security-file`）、磁盘配额（字节+文件数双上限，`/api/v1/quota`）、背压精准指标、Prometheus (`/metrics`) 与 Grafana 一键仪表盘（`deploy/grafana-dashboard.json`）。
- **架构门禁**：L0 (`memory/`) → L1 (`transport/`) → L2 (`container/`) → L3 (`adapters/`) → L5 (`kernel/`) 严格单向分层，`tools/lint/archgate.sh` 保证新增协议/Codec 时 `kernel/` 零改动。

---

## 快速开始

### 1. 一键部署（推荐，使用 `qm`）

```bash
# 第 1 步：本机安装部署工具 qm
curl -fsSL https://raw.githubusercontent.com/yejinlei/quickmedia/main/install.sh | bash

# 第 2 步：SSH 一键安装媒体服务器与管控平台
qm component install quickmedia -host 10.0.0.11
qm component install qmconsole  -host 10.0.0.11 -listen-port 8090

# 多节点集群编排
qm cluster template > topology.yaml
qm cluster deploy -f topology.yaml
```

### 2. 源码编译运行媒体服务器

```bash
# 编译单二进制
go build -o quickmedia ./cmd/quickmedia

# 启动（默认 RTSP :8554 / RTMP :1935 / HTTP :8080）
./quickmedia

# 运行全量测试与架构门禁
go test ./...
bash tools/lint/archgate.sh
```

### 3. 启动管控平台（`qmconsole`）

```bash
# 构建 Vue 3 前端（自动嵌入 Go 二进制）
cd console/web && npm install && npm run build

# 编译纯 Go 单二进制（CGO_ENABLED=0，跨平台零依赖）
cd .. && GOWORK=off CGO_ENABLED=0 go build -o qmconsole .

# 使用 SQLite 启动（默认）
./qmconsole -http :8090 -default-node http://127.0.0.1:8080

# 或使用 MySQL / TiDB 启动
./qmconsole -db-driver mysql -db-dsn "root:password@tcp(127.0.0.1:4000)/qm_console?parseTime=true"
```

---

## License

Apache-2.0
