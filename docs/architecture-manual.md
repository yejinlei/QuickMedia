# QuickMedia 架构手册

本文档面向架构师与核心开发者，系统阐述 QuickMedia 的分层设计、零拷贝媒体内核、插件扩展机制、多实例横向扩展架构、安全治理及与周边基础设施（QuickRelay / QuickMeet）的协同关系。

---

## 1. 设计原则

1. **高性能路径自研**：L0 内存池、L2 编解码/封装、L5 媒体内核三层完全自研，确保每 `Unit` 零拷贝扇出与可控的内存/延迟表现。
2. **协议无关内核（零耦合）**：`kernel/` 与 `memory/` 严禁引用任何协议名或编解码器名，新增协议或 Codec 时做到 **`kernel/` diff = 0 行**。
3. **机械化架构门禁**：通过 `tools/lint/archgate.sh` 在 CI 中强制扫描分层依赖，将架构约束固化为自动化红线。
4. **单二进制极简部署**：核心协议、内嵌 Web 控制台（`embed`）、安全引擎与 Peer Mesh 集群全部打包为单一可执行文件，零外部运行时依赖。

---

## 2. 分层架构与模块边界

```mermaid
flowchart TB
    CMD["cmd/quickmedia<br/>单二进制装配 / Control API / 安全策略 / Web UI (/ui/)"]
    CLUSTER["cluster/<br/>Peer Mesh 目录 / Singleflight 级联回源 / 防环路"]
    L3["L3 协议适配层 (adapters/)<br/>RTSP(S) / RTMP(S) / HTTP-FLV / WS-FLV / HLS(LL-HLS) / WebRTC / SRT / MPEG-TS / MoQ"]
    L2["L2 编解码与封装层 (container/)<br/>H.264 / H.265 / AAC / Opus / AnnexB / FLV / TS / Transcode"]
    L1["L1 传输层 (transport/)<br/>TCP/UDP Listener / TLS 配置"]
    L5["L5 媒体内核 (kernel/)<br/>stream (Unit) / path (状态机) / registry (注册表) / clock (NTP)"]
    L0["L0 内存与并发原语 (memory/)<br/>分级尺寸对象池 / 原子引用计数 / 环形队列"]

    CMD --> CLUSTER
    CMD --> L3
    CMD --> L2
    CMD --> L1
    CMD --> L5
    CLUSTER --> L5
    L3 --> L5
    L3 --> L2
    L3 --> L1
    L2 --> L5
    L5 --> L0
```

| 层级 | 目录 | 允许依赖 | 禁止事项（`archgate.sh` 强制校验） |
| :--- | :--- | :--- | :--- |
| **L0** | `memory/` | Go stdlib | 禁止命名任何协议或引入协议库 |
| **L1** | `transport/` | Go stdlib | 禁止命名任何编解码器 |
| **L2** | `container/` | `kernel/`, `memory/` | 不感知网络传输与协议会话 |
| **L3** | `adapters/` | `kernel/`, `container/`, `transport/` | 仅通过 `StreamReader/StreamWriter` 访问内核 |
| **L5** | `kernel/` | `memory/` | 禁止命名任何协议或引入协议库 |
| **集群** | `cluster/` | `kernel/`, `adapters/` | 复用 `path.Manager`，不破坏单机内核 |

---

## 3. 核心数据面设计

### 3.1 统一媒体货币：`Unit`
- **不可变 + 引用计数**：`stream.Unit` 是媒体面唯一流转对象，只承载 ES（Elementary Stream）级裸数据（如 H.264/H.265 AVCC、AAC AU、Opus 帧），不含任何容器头或传输头。
- **绝对时间戳**：`PTS` / `DTS` 统一锚定 `clock.NTPEpoch`，消除跨协议时钟漂移。
- **零拷贝扇出**：1 路推流扇出给 N 路订阅者时，仅对 `Unit` 执行原子 `Retain()`，消费完毕调用 `Release()` 归还对象池，Payload 全程零拷贝。

### 3.2 分级内存池（`memory/pool.go`）
- 预设 6 档尺寸阶梯：`256 B / 1 KiB / 4 KiB / 16 KiB / 64 KiB / 256 KiB`。
- 超过 `PoolMaxSize`（256 KiB）的超大载荷直接走堆分配且不归还池，防止异常大帧导致内存池 RSS 失控。
- 每档空闲槽位上限 `maxSlots = 64`，保证突发流量后内存占用可预测。

### 3.3 广电 TS 透传模式（`adapters/mpegts/passthrough.go`）
- 针对广电多路 MPEG-TS 分发场景，提供 `PassthroughHub` 零解封装直出通道，跳过 PAT/PMT/PES 解析与重复用，实测 100 路广播 **0 B/op、0 allocs/op**。

---

## 4. 插件注册表与扩展机制

所有协议适配器（`TAdapter`）与编解码器（`TCodec`）在包初始化阶段通过 `init()` 向 `kernel/registry` 注册：
- **新增协议**：在 `adapters/<proto>/` 实现 `registry.Adapter` 并在 `cmd/quickmedia/main.go` 增加一行匿名导入。
- **新增 Codec**：在 `container/<codec>/` 实现 `registry.CodecPacker` 并在 `main.go` 增加一行匿名导入（例如 `container/h265`、`adapters/moq` 均以 0 行内核改动接入）。

---

## 5. 多实例横向扩展架构（`cluster/`）

```mermaid
flowchart LR
    Pub["推流端 (FFmpeg / OBS / SRT)"] -->|RTSP / RTMP / SRT| A["Node A (Origin)<br/>path.Manager"]
    A <-->|"/_cluster/heartbeat<br/>(Peer Mesh 流目录 + TTL)"| B["Node B (Edge)<br/>path.Manager"]
    B -->|"GET /_cluster/pull<br/>(Singleflight + 防环路)"| A
    A -.->|"无损二进制 Unit 流"| B
    B -->|WS-FLV / HTTP-FLV / HLS / WebRTC| C1["观众 1..N"]
```

- **Peer Mesh 流目录与可插拔 `Directory` 接口**（`cluster/directory.go`）：默认内置零外部依赖 Peer Mesh（2–20 节点开箱即用），通过统一 `Directory` 接口可无缝替换 NATS / etcd 支撑百节点级集群。
- **Singleflight 合并回源**：同一路径在边缘节点 B 收到海量并发拉流请求时，仅向源站 A 发起 1 条回源连接，杜绝回源雪崩。
- **无损二进制线协议**：`/_cluster/pull` 先传输 Track 元数据头，随后流式传输二进制 `Unit`，完整保留编解码参数、关键帧标志与 PTS/DTS。
- **边缘空闲自动回收**：当边缘节点某回源路径本地订阅者归零且持续超过 `IdlePullTimeout`（默认 `15s`），自动断开对源站的回源连接，释放跨节点带宽。
- **防环路机制**：请求头携带 `X-QM-Visited` 与 `MaxHops`（默认 3），检测到环路立即返回 `508 Loop Detected`。

---

## 6. 录像、转码、国标 SIP、拉流代理与安全可观测架构

- **实时流级音频转码**（`container/transcode/stream.go`）：`LiveAACToOpus` 基于低延迟常驻管道将广电 ADTS AAC 实时转为 48 kHz Opus，打通浏览器 WebRTC 播放闭环。
- **广电与自适应扩展**（`adapters/rist`、`adapters/dash`、`container/ertmp.go`）：支持 RIST Simple Profile（RFC 4585 NACK 重传）、MPEG-DASH (`/dash/`)、HTTP-fMP4 (`/fmp4/`)、HTTP-TS/WS-TS (`/ts/`) 及 Enhanced-RTMP (H.265/AV1 FourCC)。
- **标准 MP4 录像、点播与抽帧截图**（`container/recorder/mp4.go`、`cmd/quickmedia/vod.go`）：支持 faststart MP4 无损录制、HTTP Range Seek 点播 (`/vod/`)、实时 JPEG 抽帧 (`/api/v1/snap`) 与旧录像自动清理。
- **非标流容错层**（`container/sanitizer.go`、`cmd/quickmedia/compat.go`）：`TimestampSanitizer` 平滑修复非标编码器零/倒退/跳变时间戳；顶层中间件自动归一化异常多斜杠路径并统一放行 CORS 预检。
- **GB/T 28181 SIP 核心**（`adapters/gb28181/sip.go`）：零外部依赖 RFC 3261 SIP 信令解析与响应构建，以 `registry.Adapter` 形态接入（`kernel/` diff = 0）。
- **动态主动拉流代理**（`cmd/quickmedia/pullproxy.go`）：通过 `/api/v1/pulls` 动态管理 SRT Caller 与 UDP MPEG-TS 常驻拉流任务，内置自动重连。
- **热更新安全引擎**（`cmd/quickmedia/security.go`）：基于读写锁 + 原子计数器实现 IP/CIDR 黑白名单与推流/拉流 Token 校验，统一覆盖 HTTP 出口与 SRT 入口，支持 `PUT /api/v1/security` 热更新与 `-security-file` 持久化落盘。
- **可观测三件套**：
  - Control API（`/api/v1/health`、`/api/v1/paths`、`/api/v1/cluster`、`/api/v1/pulls`、`/api/v1/security`）
  - Prometheus（`/metrics`）
  - 内嵌 Web 控制台（`/ui/`，含实时预览播放器）与 Webhook 生命周期事件（`cmd/quickmedia/hooks.go`）

---

## 7. 生态协同（QuickRelay / QuickMeet）

| 组件 | 定位 | 与 QuickMedia 的协同方式 |
| :--- | :--- | :--- |
| **QuickRelay** (Rust) | 超高性能 STUN/TURN 穿透中继底座 | 为 QuickMedia WebRTC (WHIP/WHEP) 提供公网 ICE/TURN 中继 |
| **QuickMedia** (Go) | 多协议汇聚与一对多超低延迟广播中枢 | 负责广电弱网接入（SRT/TS）与浏览器大规模低延迟分发 |
| **QuickMeet** (Rust) | 多对多实时互动会议 SFU + AI | 通过 WHIP/WHEP 与 QuickMedia 桥接（会议转直播 / 外部流进会） |

---

## 8. 实测性能基线（i7-8650U）

| 基准项 | 吞吐 / 耗时 | 内存分配 |
| :--- | :--- | :--- |
| `BenchmarkFanout100Subscribers`（1 推 → 100 订阅） | `8,027 ns/op`（~124,500 帧/秒） | `5 allocs/op`（零拷贝 Payload） |
| `BenchmarkFanout500Subscribers`（1 推 → 500 订阅） | `5,171 ns/op`（~193,000 帧/秒） | `4 allocs/op`（零拷贝 Payload） |
| `BenchmarkTSPassthrough100Subscribers`（TS 透传 100 路） | `8,155 ns/op` | **`0 B/op, 0 allocs/op`** |
| `BenchmarkClusterWireUnitRoundTrip`（跨节点 4KB Unit 编解码） | `3,877 ns/op`（> 1 GB/s 单核） | `7 allocs/op` |
