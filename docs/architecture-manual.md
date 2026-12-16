# QuickMedia 架构手册

本文档面向架构师与核心开发者，系统阐述 QuickMedia 的分层设计、池化媒体数据面、插件扩展机制、多实例横向扩展架构、安全治理及与周边基础设施（QuickRelay / QuickMeet）的协同关系。

---

## 1. 设计原则

1. **高性能路径自研**：L0 内存池、L2 编解码/封装、L5 媒体内核三层完全自研，通过 `Unit` 统一媒体表示、池化 Payload、独立订阅队列和有界背压控制延迟与内存；原始 TS 透传路径另做零解封装广播。
2. **协议无关内核（零耦合）**：`kernel/` 与 `memory/` 严禁引用任何协议名或编解码器名，新增协议或 Codec 时做到 **`kernel/` diff = 0 行**。
3. **机械化架构门禁**：通过 `tools/lint/archgate.sh` 在 CI 中强制扫描分层依赖，将架构约束固化为自动化红线。
4. **单二进制极简部署**：核心协议、内嵌 Web 控制台（`embed`）、安全引擎与 Peer Mesh 集群全部打包为单一可执行文件，零外部运行时依赖。

---

## 2. 架构总览

QuickMedia 的架构可以用两套互补的视角理解：

- **4+1 视图**：分别从逻辑、进程、开发、物理和关键场景描述系统，回答“系统由什么组成、如何运行、如何组织代码、部署在哪里、如何完成一次业务”。
- **协议全景**：从接入、统一媒体内核、分发和运维治理四个区域展示多媒体能力，并区分“主程序已装配”与“可复用协议组件/最小实现”。

### 2.0 支持的协议与多媒体能力思维导图

```mermaid
mindmap
  root((QuickMedia<br/>流媒体服务器))
    推流与拉流接入 Ingest
      RTSP / RTSPS
        TCP / UDP 推流
        原生 RTSP 拉流
      RTMP / RTMPS
        标准 FLV 推拉流
        Enhanced-RTMP H.265/AV1
      WebRTC WHIP
        浏览器/OBS 超低延迟推流
      SRT
        Listener / Caller
        StreamID 鉴权与弱网 ARQ
      RIST
        TR-06-1 NACK 重传
      MPEG-TS / Raw RTP
        UDP 单播 / 组播接入
        TS 零解封装透传
      GB/T 28181
        SIP REGISTER / INVITE
        PS/RTP 设备接入
      集群与持久拉流
        Peer Mesh 级联回源
        API 持久拉流任务
    分发与播放 Egress
      Web 超低延迟
        WebRTC WHEP
        MoQ / QUIC GOP 对象流
      HTTP / WS 流式直播
        HTTP-FLV / WS-FLV
        HTTP-TS / WS-TS
        HTTP-fMP4
      自适应切片直播
        HLS / LL-HLS
        MPEG-DASH CMAF
      原生协议分发
        RTSP / RTMP / SRT
      录像点播与抽帧
        标准 MP4 录制与 Range VOD
        KeyTap 实时 JPEG 截图
        零重编码场景切分
    编解码与封装 L2
      视频编码
        H.264 AVC
        H.265 HEVC
        AV1
      音频编码
        AAC
        Opus
        G.711 PCMA / PCMU
      容器与比特流
        Annex-B / AVCC / HVCC
        FLV / Enhanced-FLV
        MPEG-TS / fMP4 / MP4
    浏览器与运维生态
      Web播放器 qmwasm
        Go WASM 解复用与转封装
        MSE / WebCodecs 渲染
      安全与可观测
        热重载 IP/CIDR + Token
        Prometheus + Grafana
        内嵌 Web 控制台 /ui/
```

### 2.1 开发视图：分层架构与模块边界

```mermaid
flowchart TB
    CMD["cmd/quickmedia<br/>单二进制装配 / Control API / 安全策略 / Web UI (/ui/)"]
    CLUSTER["cluster/<br/>Peer Mesh 目录 / Singleflight 级联回源 / 防环路"]
    L3["L3 协议适配层 (adapters/)<br/>RTSP(S) / RTMP(S) / HTTP-FLV / WS-FLV / HLS(LL-HLS) / WebRTC / SRT / MPEG-TS / MoQ / RIST / GB28181<br/>kernel/pull 原生拉流注册表"]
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

> **关于“零拷贝”的口径**：当前通用直播扇出路径中，`Path.BroadcastUnit` 会为每个订阅者调用 `stream.NewUnit(u)`，Payload 经对象池分配后复制；各订阅者拥有独立 buffer 和独立引用计数，队列溢出释放时不会影响其他订阅者（`kernel/path/path.go:286-311`、`kernel/stream/stream.go:156-186`）。这里的“零拷贝”主要指**不做协议解析/再封装、元数据浅传递、Payload 使用池化内存**，并非 N 个订阅者共享同一块 Payload。`PassthroughHub` 的原始 TS 分片广播是另一条独立路径，其基准测试可做到 0 B/op、0 allocs/op。

### 2.2 逻辑视图：统一媒体内核与插件契约

逻辑视图关注系统职责，而不是进程和端口。协议适配器与编解码模块通过注册表接入，所有媒体在 `Unit` 处会合。

```mermaid
flowchart LR
    subgraph Sources["上游与接入"]
        ENC["编码器 / OBS / FFmpeg"]
        CAM["摄像头 / 国标平台"]
        UDP["UDP / 组播 MPEG-TS"]
        BROWSER_PUB["浏览器 WHIP"]
        PEER_IN["集群其他节点"]
        REMOTE["远端拉流源<br/>RTSP/RTMP/SRT/RIST/WebRTC/MoQ/UDP/GB28181"]
    end

    subgraph Access["协议接入 L3"]
        RTSP["RTSP / RTSPS"]
        RTMP["RTMP / RTMPS"]
        SRT["SRT Listener / Caller"]
        WEB["WHIP / WebRTC"]
        TSIN["MPEG-TS / Raw RTP"]
        SIP["GB28181 SIP<br/>REGISTER + INVITE"]
        PULL["kernel/pull 注册表<br/>原生拉流"]
    end

    subgraph Kernel["协议无关媒体内核 L5"]
        REG["registry<br/>Adapter / CodecPacker / Capability"]
        MGR["path.Manager<br/>路径状态机 / 单发布者"]
        PATH["Path<br/>多订阅者广播 / 背压"]
        UNIT["stream.Unit + Track<br/>ES Payload / PTS / DTS / Key"]
        CLOCK["clock<br/>时钟锚定"]
    end

    subgraph Codec["编解码与容器 L2"]
        H264["H.264 / H.265"]
        AAC["AAC / Opus"]
        PACK["RTP / FLV / TS / fMP4 / Ogg"]
        TRANS["AAC → Opus<br/>可选 FFmpeg 管道"]
        REC["MP4 Recorder / Snap / VOD"]
    end

    subgraph Delivery["协议分发"]
        FLV["HTTP-FLV / WS-FLV"]
        HLS["HLS / LL-HLS"]
        DASH["DASH MPD / HTTP-fMP4"]
        WHEP["WHEP / WebRTC"]
        TS["HTTP-TS / WS-TS / UDP-TS"]
        MOQ["MoQ 风格对象流"]
        RTSPOUT["RTSP / RTMP / SRT 播放"]
    end

    ENC --> RTSP & RTMP & SRT
    CAM --> SIP
    UDP --> TSIN
    BROWSER_PUB --> WEB
    PEER_IN --> REG
    REMOTE --> PULL
    REMOTE --> SIP

    RTSP & RTMP & SRT & WEB & TSIN & SIP --> REG
    PULL --> REG
    REG --> MGR --> PATH --> UNIT
    UNIT --> CLOCK
    UNIT --> H264 & AAC
    H264 & AAC --> PACK
    AAC --> TRANS
    UNIT --> REC
    PACK --> FLV & HLS & DASH & WHEP & TS & MOQ & RTSPOUT
```

**阅读这张图时要抓住三条边界**：

1. **接入协议可以很多，内核只有一种媒体货币**：上游把 RTP、FLV tag、TS PES 等线缆格式转换为 `Unit`，下游再按目标协议重新打包。
2. **`registry` 是依赖倒置点**：`kernel/` 定义接口，`adapters/` 与 `container/` 实现接口；主程序负责一次性装配。
3. **录制、截图、集群回源也是内核客户端**：它们不绕过 `path.Manager` 直接读取某个协议的连接，因此能够复用同一套订阅、时钟和背压机制。

### 2.3 进程视图：单进程内的并发与生命周期

默认部署只有一个 `quickmedia` 进程，但进程内部不是“一个大循环”，而是多个网络 Accept Loop、会话 Goroutine、每路径广播与订阅队列、HLS 切片 Feed、集群心跳/回源任务的组合。

```mermaid
flowchart TB
    subgraph Process["quickmedia 进程"]
        MAIN["main / run<br/>配置、装配、信号与优雅退出"]

        subgraph Listeners["网络监听"]
            RTSPL["RTSP(S) Listener :8554<br/>RTP/RTCP UDP :8000/:8001"]
            RTMPL["RTMP(S) Listener :1935"]
            HTTPL["HTTP Listener :8080"]
            SRTL["SRT UDP Listener :9000"]
        end

        subgraph Sessions["会话与任务 Goroutine"]
            RTSPSES["RTSP Session / ServerStream"]
            RTMPSES["每条 RTMP 连接一个 Goroutine"]
            HTTPSES["HTTP 请求上下文 / WS 连接"]
            SRTSES["SRT Connection"]
            HLSFEED["每 Path 的 HLS Muxer Feed"]
            PULL["主动拉流代理与自动重连"]
            CLUSTERTASK["Peer 心跳 / Directory / Idle 回收"]
        end

        subgraph Media["共享媒体状态"]
            MANAGER["path.Manager<br/>100ms Sweep / Retain"]
            PATHS["Path 状态与发布者"]
            SUBS["每个 Subscription 独立有界 Ring"]
            POOL["memory 对象池 / Unit 引用计数"]
        end

        subgraph Governance["横切治理"]
            SEC["SecurityManager<br/>IP ACL + Token 热更新"]
            METRICS["Control API / Metrics / Hooks"]
            VOD["Recorder / VOD / Snap"]
        end
    end

    MAIN --> RTSPL & RTMPL & HTTPL & SRTL
    RTSPL --> RTSPSES
    RTMPL --> RTMPSES
    HTTPL --> HTTPSES
    SRTL --> SRTSES
    HTTPSES --> HLSFEED
    MAIN --> PULL & CLUSTERTASK

    RTSPSES & RTMPSES & HTTPSES & SRTSES & HLSFEED & PULL & CLUSTERTASK --> MANAGER
    MANAGER --> PATHS --> SUBS --> POOL
    HTTPSES --> SEC
    MANAGER --> METRICS
    SUBS --> VOD
```

生命周期上有三个关键设计：

- **连接生命周期 ≠ 路径生命周期**：RTSP `ServerStream`、HLS Muxer 按 Path 共享；某个观众离开，不应销毁其他观众正在消费的流。
- **HTTP 请求上下文 ≠ HLS 切片生命周期**：HLS Muxer 使用独立 context，否则播放清单请求返回后，订阅会被立即取消（`adapters/hls/hls.go:72-79`）。
- **发布者离开 ≠ 进程立即清理 Path**：默认保留 5 秒，给编码器重连留下窗口；但 `PublisherLost` 会关闭现有订阅者，避免残留订阅让后续重连一直收到 409。

### 2.4 物理视图：单机、边缘集群与周边系统

QuickMedia 的“物理视图”不是必须依赖 Kubernetes 或数据库，而是**一个二进制 + 可选对等节点 + 可选外部基础设施**。默认元数据和安全策略均在本地，录像写入本地目录。

```mermaid
flowchart LR
    subgraph Field["现场 / 公网"]
        CAM["摄像头 / 编码器"]
        OBS["OBS / FFmpeg"]
        BROWSER["浏览器 / 播放器"]
    end

    subgraph NodeA["中心或源站 Node A"]
        QMA["quickmedia 单二进制"]
        RECA["./recordings<br/>MP4 / VOD"]
        SECA["security.json<br/>可选持久化"]
        QMA --- RECA
        QMA --- SECA
    end

    subgraph NodeB["边缘 Node B"]
        QMB["quickmedia 单二进制"]
    end

    subgraph Optional["可选周边"]
        RELAY["QuickRelay<br/>STUN / TURN"]
        MEET["QuickMeet<br/>会议 SFU"]
        PROM["Prometheus / Grafana"]
        HOOK["Webhook Receiver"]
        NATS["NATS / etcd<br/>Directory 扩展实现"]
    end

    CAM -->|"RTSP / UDP-TS"| QMA
    OBS -->|"RTMP / SRT / RTSP"| QMA
    BROWSER -->|"WHEP / HTTP-FLV / HLS / DASH"| QMB
    QMB <-->|"心跳 + 流目录"| QMA
    QMB -->|"/_cluster/pull<br/>Unit 二进制级联"| QMA
    BROWSER -.->|"公网 ICE / TURN"| RELAY
    MEET <-->|"WHIP / WHEP / RTSP"| QMA
    QMA -->|"/metrics"| PROM
    QMA -->|"生命周期事件"| HOOK
    QMA -.->|"可插拔目录"| NATS
```

**规模边界**：内置 Peer Mesh 面向约 2–20 个节点的零依赖部署；更大规模应替换 `Directory` 实现，并配合外部负载均衡、DNS/调度和共享存储。集群解决的是“边缘节点回源与出口扩展”，不是把单路媒体切分到多台机器上做分布式转码。

### 2.5 场景视图：一次直播的完整链路（4+1 的“+1”）

以“FFmpeg 通过 SRT 推流，浏览器通过 WebRTC 观看”为例：

```mermaid
sequenceDiagram
    autonumber
    participant E as FFmpeg / 编码器
    participant S as SRT Adapter
    participant M as path.Manager / Path
    participant R as Subscription Ring
    participant W as WebRTC WHEP
    participant B as 浏览器

    E->>S: SRT + MPEG-TS 推流（streamid=publish:path）
    S->>M: Publish(path, tracks)
    M-->>S: StreamWriter
    loop 每个 TS / 音频视频帧
        S->>S: TS 解复用、转换为 Unit
        S->>M: WriteUnit(Unit)
        M->>M: 时间戳校验 / 配置帧处理 / 统计
        M->>R: 为每个订阅者复制并入队（非阻塞）
    end

    B->>W: POST /whep?path=...（SDP Offer）
    W->>M: Play + Subscribe(path)
    M-->>W: 独立 Subscription
    W->>W: SDP/ICE/DTLS/SRTP 协商
    W-->>B: SDP Answer
    loop 播放期间
        R-->>W: ReadUnit（阻塞等待）
        W->>W: RTP 打包 + 每连接时钟转换
        W-->>B: SRTP 媒体包
    end

    alt 消费过慢
        M->>R: drop-gop / pause / evict
        R-->>W: 丢弃到关键帧或关闭订阅
    else 发布者断开
        S->>M: End / PublisherLost
        M->>R: 关闭现有订阅，Path 进入 Retain
    end
```

这个场景把 4+1 的各视图串起来：网络协议属于进程视图，`Path`/`Subscription` 属于逻辑视图，`adapters`→`kernel` 的依赖属于开发视图，源站与边缘节点属于物理视图。

### 2.6 协议全景：多协议接入、统一内核与多端分发

下图按“上游 → QuickMedia → 下游”的方式组织，完整展示多协议接入、统一媒体内核、多端分发以及集群回源和治理能力。

```mermaid
flowchart LR
    subgraph IN["推流 / 接入侧"]
        direction TB
        I_RTSP["RTSP / RTSPS<br/>ANNOUNCE + RECORD"]
        I_RTMP["RTMP / RTMPS"]
        I_SRT["SRT Listener / Caller<br/>MPEG-TS + ARQ"]
        I_WHIP["WebRTC WHIP"]
        I_TS["UDP MPEG-TS / Raw RTP"]
        I_GB["GB/T 28181<br/>SIP 消息核心"]
        I_CLUSTER["集群节点<br/>/_cluster/pull"]
    end

    subgraph QM["QuickMedia 单二进制"]
        direction TB
        ADP["协议适配层 L3<br/>会话、SDP、信令、时钟转换"]
        CORE["统一媒体内核 L5<br/>Path / Subscription / Unit / 背压"]
        PACK["编解码与容器 L2<br/>H.264 / H.265 / AAC / Opus<br/>RTP / FLV / TS / fMP4 / Ogg"]
        GOV["安全 · API · Metrics · Hooks<br/>录像 · 截图 · VOD · Peer Mesh"]
        ADP --> CORE --> PACK
        GOV -.-> CORE
    end

    subgraph OUT["拉流 / 播放侧"]
        direction TB
        O_RTSP["RTSP / RTSPS"]
        O_RTMP["RTMP / RTMPS"]
        O_FLV["HTTP-FLV / WS-FLV"]
        O_HLS["HLS / LL-HLS"]
        O_DASH["MPEG-DASH MPD"]
        O_FMP4["HTTP-fMP4"]
        O_WHEP["WebRTC WHEP"]
        O_TS["HTTP-TS / WS-TS"]
        O_MOQ["MoQ 风格对象流<br/>GET /moq"]
        O_SRT["SRT 播放 / 弱网分发"]
    end

    subgraph AUX["录制、运维与生态"]
        REC["MP4 录制 / Range Seek 点播 / JPEG 截图"]
        UI["Web 控制台 / 四协议 Demo"]
        PROM["Prometheus / Control API / Webhook"]
        ECO["QuickRelay STUN/TURN · QuickMeet SFU"]
    end

    I_RTSP & I_RTMP & I_SRT & I_WHIP & I_TS & I_CLUSTER --> ADP
    I_GB -->|"GB28181 puller<br/>PS-over-RTP"| ADP
    PACK --> O_RTSP & O_RTMP & O_FLV & O_HLS & O_FMP4 & O_WHEP & O_TS & O_MOQ & O_SRT
    PACK -->|"H.264 + AAC CMAF 分片"| O_DASH
    CORE --> REC
    GOV --> UI & PROM
    O_WHEP -.-> ECO

    classDef ingress fill:#0f3d3e,stroke:#2dd4bf,color:#ecfeff
    classDef core fill:#1e293b,stroke:#60a5fa,color:#f8fafc
    classDef egress fill:#3b2f16,stroke:#fbbf24,color:#fffbeb
    classDef aux fill:#2d1b3d,stroke:#c084fc,color:#faf5ff
    class I_RTSP,I_RTMP,I_SRT,I_WHIP,I_TS,I_GB,I_CLUSTER ingress
    class ADP,CORE,PACK,GOV core
    class O_RTSP,O_RTMP,O_FLV,O_HLS,O_DASH,O_FMP4,O_WHEP,O_TS,O_MOQ,O_SRT egress
    class REC,UI,PROM,ECO aux
```

#### 协议能力与实际入口

> 下表以当前源码为准。“已挂载”表示 `cmd/quickmedia/main.go` 已启动监听或注册 HTTP 路由；“组件/最小实现”表示代码和测试中已有协议处理能力，但尚未形成与 RTSP、RTMP、SRT 相同的开箱即用完整服务。

| 协议 / 能力 | 推流或接入 | 播放或分发 | 默认入口 / 路径 | 当前代码形态 |
| :--- | :---: | :---: | :--- | :--- |
| **RTSP / RTSPS** | 支持 | 支持 | `:8554`；RTP/RTCP UDP `:8000/:8001` | 已挂载；基于 `gortsplib/v5`，支持 TCP 交织与 UDP，证书配置后同端口启用 TLS |
| **RTMP / RTMPS** | 支持 | 支持 | `:1935` | 已挂载；基于 `gortmplib`，证书配置后同端口启用 RTMPS |
| **HTTP-FLV** | — | 支持 | `/<path>.flv` | 已挂载；HTTP GET 长连接，FLV tag 直出 |
| **WS-FLV** | — | 支持 | `ws://host:8080/<path>.flv` | 已挂载；与 HTTP-FLV 共用处理器，按 Upgrade 区分 |
| **HLS** | — | 支持 | `/live/<path>/index.m3u8` | 已挂载；默认 MPEG-TS 切片（仅 H.264 视频 + MPEG-4 音频），Path 级共享 Muxer |
| **LL-HLS** | — | 支持 | 同上，启动加 `-llhls` | fMP4/CMAF、200ms part；接受 H.265/AV1；实际兼容性需以播放器与端到端测试为准 |
| **HLS (fMP4)** | — | 支持 | 同上，启动加 `-fmp4hls` | CMAF 2.0 分片；接受 H.265/AV1（MPEG-TS 变体仅 H.264，遇 H.265/AV1 会快速失败并提示切换变体） |
| **WebRTC WHIP** | 支持 | — | `POST /whip?path=...` | 已挂载；基于 Pion，SDP 一次往返，非 trickle ICE |
| **WebRTC WHEP** | — | 支持 | `POST /whep?path=...` | 已挂载；面向 H.264/H.265 + Opus，无隐式转码；B 帧 H.264 会按协商拒绝；H.265 已实现但未端到端验证 |
| **SRT** | 支持 | 支持 | UDP `:9000`，`streamid=publish\|read:<path>` | Listener 已挂载；基于 `gosrt`，MPEG-TS over SRT、ARQ、可选加密与鉴权 |
| **SRT Caller 拉流** | 支持主动回源 | — | `/api/v1/pulls` | 已挂载；`adapters/srt/pull.go` 原生 SRT 拨号拉流，自动重连，无需外部 FFmpeg |
| **UDP MPEG-TS** | 支持 | — | `/api/v1/pulls` 创建 `udp://...` 任务；也可调用 `StartUDPReceiver` | 支持 UDP 接收、TS 解复用和 H.264/H.265/AAC 转 `Unit` |
| **HTTP-TS / WS-TS** | — | 支持 | `/ts/<path>.ts` | 已挂载；HTTP 与 WebSocket 共用 TS 流处理 |
| **MPEG-DASH** | — | 部分完成：CMAF 分片可解码，实时 MPD 播放未闭环 | `/dash/<path>/manifest.mpd`、`init.mp4`、`chunk-N.m4s` | 动态 MPD + H.264/AAC CMAF 分片；保留最近 12 段并传播鉴权 query。真实 FFmpeg 推流的单分片及多分片拼接可由 FFmpeg 解码（仍有音频 DTS 非单调告警），但 FFmpeg 直接打开动态 MPD 仍出现分片时间/加载错误，不能视为完整 DASH 播放。H.265/Opus、多码率自适应与完整 UTC 时间轴也未实现 |
| **HTTP-fMP4** | — | 支持 H.264 + AAC | `/fmp4/<path>.mp4` | 与 DASH 共享分段器，持续输出 `ftyp+moov` 与 `moof+mdat`；客户端断开或空闲超时后退订 |
| **MoQ 风格对象流** | — | 支持 | `GET /moq?path=<path>` | 已挂载；按关键帧划分 Group 的自定义二进制对象流，经 HTTP/1.1、HTTP/2 输出。HTTP/3 需外层 QUIC/HTTP3 服务，当前主程序不是完整标准 MoQ 栈 |
| **RIST** | 组件 | 组件 | `/api/v1/pulls`（`rist://` 拉流） | `adapters/rist`：实现 TR-06-1 相关的 RTP 序号、RTCP Generic NACK 编解码和有界重传缓冲；`pull.go` 提供原生 RIST 拨号拉流（`rist://host:port`），经 `/api/v1/pulls` 挂载 |
| **GB/T 28181** | 支持主动拉流 | — | `/api/v1/pulls`（`gb28181://` 拉流） | `adapters/gb28181`：RFC 3261 SIP 事务栈（REGISTER digest → INVITE → ACK），QuickMedia 作为平台侧 UAC 向设备拉流，收 MPEG-2 PS-over-RTP（H.264/H.265/AAC）；PS demuxer 跨 RTP 包重组 AU。经 `kernel/pull` 注册表挂载 |
| **RTSP / RTMP / WebRTC / MoQ 拉流** | 支持主动回源 | — | `/api/v1/pulls`（`rtsp://`、`rtmp://`、`webrtc://`、`moq://`） | 各 `adapters/*/pull.go`：原生拨号拉流，自动重连，经 `kernel/pull` 注册表挂载 |
| **Raw RTP** | Receiver 组件 | — | `StartRawRTPReceiver` | 提供 UDP RTP 解析/接收组件及测试，未作为主程序独立监听协议 |
| **TS 零解封装透传** | Hub 组件 | Hub 组件 | `NewPassthroughHub` | 提供原始 188 字节 TS chunk 的非阻塞广播与基准；当前未看到它接入主程序的 UDP→HTTP/WS 全链路。通用 HTTP-TS 仍走解复用/重封装路径 |
| **集群内部协议** | 支持跨节点回源 | 支持跨节点播放 | `/_cluster/heartbeat`、`/_cluster/pull` | 已挂载；Peer Mesh 流目录、Singleflight、防环路、空闲回源回收 |

#### 编解码与容器支持边界

| 编解码器 / 格式 | 当前主要落点 | 需要注意的边界 |
| :--- | :--- | :--- |
| **H.264 / AVC** | RTSP、RTMP、FLV、TS、RTP、fMP4、WebRTC、HLS | 最完整的跨协议链路；WebRTC 对 B 帧有限制 |
| **H.265 / HEVC** | `container/h265`、TS 解复用、WebRTC(WHIP/WHEP) 协商与收发、HLS(fMP4/LL-HLS) | WebRTC 收发与 HLS fMP4 变体已接通（WebRTC 尚未经真实浏览器端到端验证）；RTSP/RTMP/RTMP-over-WebSocket 未接通，不能仅凭存在 `h265` 包推断 |
| **AAC** | RTSP、RTMP、FLV、TS、ADTS、RTP | 参数主要保存在 `Track.Params`；WebRTC 不直接使用 AAC |
| **Opus** | `container/opus`（Ogg/RFC 7845）、WebRTC | WebRTC 音频优先 Opus；AAC→Opus 工具依赖外部 FFmpeg 子进程，当前 WebRTC 协商路径注明“无隐式转码” |
| **Enhanced-RTMP** | `container/ertmp.go` 提供扩展头、FourCC（H.265 `hvc1`、AV1 `av01`、VP9 `vp09`）解析/构建辅助 | 这些常量和工具不等于 RTMP 适配器已完成所有现代编码的端到端协商与传输 |
| **MP4 / faststart** | `container/recorder`、`/vod/`、Range Seek | 主要面向 QuickMedia 自己的录像与回放 |

这些边界不是为了削弱协议图，而是为了让架构图可用于实际选型：**协议名字出现在 README 中，不代表每一种封装都已经达到同等的生产完整度。** 部署前应使用目标编码器、播放器和弱网条件做端到端验证。

---

## 3. 核心数据面设计

### 3.1 统一媒体货币：`Unit`
- **不可变 + 引用计数**：`stream.Unit` 是媒体面唯一流转对象，只承载 ES（Elementary Stream）级裸数据（如 H.264/H.265 AVCC、AAC AU、Opus 帧），不含任何容器头或传输头。
- **绝对时间戳**：`PTS` / `DTS` 统一锚定 `clock.NTPEpoch`，消除跨协议时钟漂移。
- **池化扇出**：1 路推流广播给 N 路订阅者时，为每个订阅者创建独立 `Unit` 并复制 Payload；元数据复制、Payload 使用分级对象池，消费完毕调用 `Release()` 归还对象池。各订阅者的 Buffer 生命周期独立，避免慢消费者队列溢出时误释放其他订阅者仍在读取的数据。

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

```mermaid
flowchart LR
    subgraph Kernel["kernel（零外部依赖）"]
        PU["Path.BroadcastUnit<br/>唯一广播点"]
    end

    PU -->|Retain/Release| Fan["订阅者扇出<br/>HTTP-FLV / HLS / WebRTC …"]
    PU -->|"KeyTap 旁路<br/>只关键帧·严格非阻塞"| Tap["KeyTap<br/>chan *Unit"]

    Fan --> Tap
    Tap -->|"每个 tap 一份<br/>NewUnit 独立副本"| Snaps["抽帧 / 事件检测<br/>/api/v1/snap"]

    PU -->|"独立 SubscriptionImpl<br/>完整元素流"| SC["SceneCutter"]
    SC -->|"PTS 间隔阈值 + 段长上限"| Rot["ffmpeg -c copy<br/>分段 MP4"]

    subgraph Agent["管理面（admin 门控）"]
        API["/api/v1/scenecut<br/>启停 · 查询"]
        MET["/metrics<br/>scenecut_*"]
    end

    SC --> API
    SC --> MET

    style PU fill:#ff9966
    style Tap fill:#99cc99
    style SC fill:#99cc99
    style API fill:#66b3ff
```

- **关键帧旁路 KeyTap**（`kernel/path/path.go`）：广播路径的唯一广播点 `BroadcastUnit` 在关键帧分支上向每个已注册 `KeyTap` 镜像**独立副本**（`stream.NewUnit` 深拷贝，规避共享指针的引用计数错乱），投递采用**严格非阻塞** `select`——tap 忙即丢弃该 tap 的关键帧，绝不阻塞或拖慢直播扇出。这是"只要关键帧"类应用（实时 JPEG 抽帧、事件检测、AI 取帧）的统一挂载点，且不改动任何协议适配器的转发路径。
- **智能场景切分**（`container/recorder/scenecut.go`）：以**独立订阅**消费完整元素流（非 KeyTap，因需完整 GOP），以**关键帧 PTS 间隔阈值**（媒体时间而非墙钟，流暂停/卡顿时不误判）判定场景边界，叠加最大段长硬上限（静态相机也产出可回看文件）；将 kernel 的 AVCC 元素流经 `container.AnnexB` / `h265.ToAnnexB` 转 Annex-B 后喂外部 `ffmpeg -c copy`，**零重编码**分段写 MP4，慢 ffmpeg 只延迟本片段、绝不拖慢直播。
- **Agent 运维面**（`cmd/quickmedia/scenecut.go`）：`SceneCutManager` 以长期生命周期 context（不随 HTTP 请求消失）管理每个路径的切分会话，提供幂等启停、按 path 隔离的输出目录（路径穿越已消毒），通过既有 metrics provider 机制注入 `quickmedia_scenecut_*` 指标，并以 admin 门控端点 `/api/v1/scenecut` 暴露启停与查询——AI（或人工）媒体运维员可全代码驱动，无需触碰任何协议适配器。


- **实时流级音频转码工具**（`container/transcode/stream.go`）：`LiveAACToOpus` 通过外部 FFmpeg 常驻子进程将 ADTS AAC 转为 48 kHz Opus/Ogg；它是可复用的转码管道，当前未自动接入 WebRTC 协商链路，WebRTC 对不匹配的音频编码按无共同 Profile 拒绝。
- **广电与自适应扩展**（`adapters/rist`、`adapters/dash`、`container/ertmp.go`）：提供 RIST Simple Profile 相关的 RFC 4585 NACK 与重传缓冲组件、DASH 动态 MPD 与 H.264/AAC CMAF 分片、HTTP-fMP4、HTTP-TS/WS-TS (`/ts/`)，以及 Enhanced-RTMP 的 H.265/AV1/VP9 FourCC 工具。各能力的完整接线程度见 2.6 节矩阵。
- **标准 MP4 录像、点播与抽帧截图**（`container/recorder/mp4.go`、`cmd/quickmedia/vod.go`）：支持 faststart MP4 无损录制、HTTP Range Seek 点播 (`/vod/`)、实时 JPEG 抽帧 (`/api/v1/snap`) 与旧录像自动清理。
- **非标流容错层**（`container/sanitizer.go`、`cmd/quickmedia/compat.go`）：`TimestampSanitizer` 平滑修复非标编码器零/倒退/跳变时间戳；顶层中间件自动归一化异常多斜杠路径并统一放行 CORS 预检。
- **GB/T 28181 拉流接入**（`adapters/gb28181/`）：QuickMedia 作为平台侧 UAC，经 `gb28181://` 源向设备 SIP server 发起 REGISTER（GB/T 28181 digest：`MD5(password + realm + deviceID)`）→ INVITE（SDP offer，`m=video <port> RTP/AVP 96` + `a=rtpmap:96 PS/90000` + `a=recvonly`）→ ACK，随后在本地 RTP 端口收 MPEG-2 **PS-over-RTP**。`ps.go` 的 PS demuxer 处理 H.264/H.265/AAC、跨 RTP 包重组 AU（`PES_packet_length` 追踪残包）；`sip_client.go` 以 Via `branch` 为键的事务栈保证两个 REGISTER 与 INVITE 不串号；`rtp.go` 解析 RTP 头（CSRC/扩展/padding）。`kernel/` diff = 0。
- **动态主动拉流代理**（`cmd/quickmedia/pullproxy.go` + `kernel/pull/`）：`kernel/pull` 定义协议无关 `Puller` 接口（`Scheme()` + `Pull(ctx, mgr, source, localPath, onRunning)`），各协议在 `init()` 注册；`/api/v1/pulls` 通过注册表按 URL scheme 解析到具体 puller，**不再按协议名特判**。已注册 8 种：`rtsp`、`rtmp`、`srt`、`rist`、`moq`、`webrtc`、`udp`、`gb28181`。任务内置自动重连（2s 指数退避），凭据自动脱敏。
- **热更新安全引擎**（`cmd/quickmedia/security.go`）：基于读写锁 + 原子计数器实现 IP/CIDR 黑白名单与推流/拉流 Token 校验，统一覆盖 HTTP 出口与 SRT 入口，支持 `PUT /api/v1/security` 热更新与 `-security-file` 持久化落盘。
- **可观测三件套**：
  - Control API（`/api/v1/health`、`/api/v1/paths`、`/api/v1/cluster`、`/api/v1/pulls`、`/api/v1/security`）
  - Prometheus（`/metrics`）
  - 内嵌 Web 控制台（`/ui/`，含实时预览播放器）与 Webhook 生命周期事件（`cmd/quickmedia/hooks.go`）

### 6.1 磁盘配额、背压可观测与 Grafana

```mermaid
flowchart LR
    subgraph Quota["container/recorder/quota.go"]
        DQ["DiskQuota<br/>interval 扫描"]
        PRUNE["Prune()<br/>oldest-first 贪心"]
        GRACE["grace 窗口 60s<br/>保护正在写的段"]
    end
    DQ --> PRUNE
    PRUNE --> GRACE

    subgraph BP["kernel/path/path.go"]
        BCAST["BroadcastUnit<br/>驱逐循环"]
        EVICT["evicted atomic.Uint64<br/>仅计 CancelRingFull"]
        SUBLOSS["subscriberLoss()<br/>Σ subs[].UnitsDropped"]
    end
    BCAST --> EVICT
    BCAST --> SUBLOSS

    QMET["/metrics<br/>quota_*"] --> QUOTAAPI["/api/v1/quota<br/>GET 水位 · POST 强制修剪"]
    BPMET["/metrics<br/>units_backpressured<br/>subscribers_evicted"] --> GRAF["deploy/grafana-dashboard.json<br/>12 面板一键导入"]

    style DQ fill:#ff9966
    style BCAST fill:#ff9966
    style GRAF fill:#99cc99
```

- **磁盘配额**（`container/recorder/quota.go`）：`DiskQuota` 对每个注册目录做字节+文件数双上限修剪，`os.ReadDir` 收集 → 按 mtime oldest-first 排序 → **从最新往回贪心保留**，超限即删最旧；`grace`（默认 60s）内 mtime 的文件视为正在写（ffmpeg 段/滚动录像只在关闭时才有最终 mtime），**永不删除**；`Run(ctx)` 按 interval 定时扫描（启动即一次），`Prune()` 幂等且可被管理端点显式调用；遥测 `QuotaStats` 反映修剪**后**的存量（`kept`/`keptTotal`），避免显示"已修剪但仍超限"的矛盾。接线在 `cmd/quickmedia/quota.go`：`startDiskQuota` 在三个 cap 全为 0 时返回 nil（**默认部署零改动**），`quotaProvider` 注入 `/metrics`，admin 门控 `/api/v1/quota` 暴露 GET（水位）/ POST（强制修剪）。
- **背压可观测**（`kernel/path/path.go`）：`PathStats.UnitsBackpressured` = `subscriberLoss()` 遍历 `p.subs` 求和 `SubscriptionStats.UnitsDropped`（来自 `ring.Dropped()`），把订阅者环溢出/丢弃策略的**订阅侧**丢失汇聚到 path 级；`PathStats.SubscribersEvicted` 用 `atomic.Uint64` 在 `BroadcastUnit` 驱逐循环里按 `Reason()==CancelRingFull` 精确计数，**排除主动取消**，避免把普通 teardown 混进背压告警。重连退避 `kernel/path/reconnect.go` 的 `ReconnectPolicy` 是纯值指数+jitter，无共享状态。
- **Grafana 仪表盘**（`deploy/grafana-dashboard.json`）：schema 39，12 面板，Prometheus 数据源变量 `${DS_PROMETHEUS}`，模板变量 `instance`/`path`（`label_values`），覆盖吞吐/带宽/丢帧/会话/场景/配额全维度，`deploy/prometheus.yml` 的 `job: quickmedia` 对齐。

### 6.2 日志与请求级链路追踪（`observability/trace`）

**原则：`kernel/` 零依赖、`adapters/` 可感知、`cmd/` 装配。** `observability/trace` 只依赖标准库（`log/slog`），因此 `kernel/` 即便未来需要记录，也不会反向依赖具体协议——这保持了第 1 节"协议无关内核"的硬约束。

```mermaid
flowchart LR
    subgraph HTTP["HTTP 入口 (cmd/quickmedia)"]
        MW["trace.Middleware<br/>mint/reuse request_id<br/>echo X-Request-Id"]
        MUX["http.ServeMux<br/>/live /dash /whep /api"]
    end
    subgraph NONHTTP["非 HTTP 入口 (adapters)"]
        RTSP["rtsp OnAnnounce"]
        SRT["srt session"]
        RIST["rist datagram"]
        RTMP["rtmp session"]
        PULL["pull 拉流<br/>rtsp/rtmp/srt/rist/webrtc/moq/udp/gb28181"]
    end
    subgraph K["kernel/path<br/>mgr.Publish / mgr.Play"]
        PUB["SinkRequest"]
    end
    MW --> MUX
    RTSP --> PUB
    SRT --> PUB
    RIST --> PUB
    RTMP --> PUB
    PULL --> PUB
    KERN["kernel/stream<br/>Unit + ctx"] --> MEDIA["media plane"]
    PUB --> KERN
    TRACE["observability/trace<br/>L(ctx).Info/..."]
    KERN --> TRACE
    style TRACE fill:#99cc99
```

- **入口**：HTTP 侧 `trace.Middleware` 包裹整个 `ServeMux`（`compatMiddleware` 之外层），每次请求 `mint` 或复用入站 `X-Request-Id`，注入 `context` 并在响应头回显；控制面路径（`/api/*`、`/metrics`、`/_cluster`、`/moq`）记录访问日志，媒体面只注入 ID 不刷日志（高频噪声控制）。非 HTTP 侧：RTSP `OnAnnounce`、RTMP `acceptRTMP` 的每连接 goroutine、SRT `acceptLoop` 的每会话 goroutine、RIST `handleDatagram` 的首包，各自 mint 一个 `request_id` 并随会话生命周期传播。
- **传播**：`request_id` 通过 `trace.WithID(ctx, id)` 存入 `context`，`mgr.Publish/Play` 收到的 `ctx` 即携带该 ID，最终由 `trace.L(ctx)` 输出——发布端（RTSP/RTMP/SRT/RIST）与拉流端（HLS/WebRTC/FLV）的日志因此共享同一 `request_id`，可跨协议链路串联。
- **配置**：`-log-format`（text/json）、`-log-level`（slog 级别）、`-request-id`（关闭时 `WithID`/`Middleware` 均为 no-op，热路径零开销）。标准库 `log` 被重定向到同一 `slog` 处理器，历史 `log.Printf` 调用点自动并入统一输出。
- **装配**：`trace.Init(os.Stderr, ...)` 在 `main()` 中 `run(c)` 之前调用；`trace.SetEnabled(c.RequestID)` 同步开关。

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
| `BenchmarkFanout100Subscribers`（1 推 → 100 订阅） | `8,027 ns/op`（~124,500 帧/秒） | `5 allocs/op`（Payload 经对象池复制，非共享零拷贝） |
| `BenchmarkFanout500Subscribers`（1 推 → 500 订阅） | `5,171 ns/op`（~193,000 帧/秒） | `4 allocs/op`（Payload 经对象池复制，非共享零拷贝） |
| `BenchmarkTSPassthrough100Subscribers`（TS 透传 100 路） | `8,155 ns/op` | **`0 B/op, 0 allocs/op`** |
| `BenchmarkClusterWireUnitRoundTrip`（跨节点 4KB Unit 编解码） | `3,877 ns/op`（> 1 GB/s 单核） | `7 allocs/op` |


---

## 节点角色分层、地域亲和与优雅排空

QuickMedia 集群默认以无中心对等 `peer` 模式运行，同时支持通过 `-role` 与 `-region` 实现生产级职责分层与就近回源：

| 角色 (`-role`) | 定位 | 选源优先级 | 适用场景 |
| :--- | :--- | :---: | :--- |
| **`origin`** | 源站 / 接入节点 | 1（最高） | 承接推流与持久拉流，不直接暴露给海量公网观众 |
| **`relay`** | 区域汇聚中继 | 2 | 跨地域汇聚回源，支撑百节点级扩展 |
| **`peer`** | 对等节点（默认） | 3 | 2–30 节点零配置互联 |
| **`edge`** | 边缘分发节点 | 4 | 面向海量观众拉流，按需向 `origin`/`relay` 回源 |
| **`worker`** | 旁路处理节点 | 5 | 专注 MP4 录像、SceneCut 场景切分与 KeyTap 抽帧 |

- **智能选源（`FindOrigins`）**：自动剔除 `draining` 节点 → **同 `-region` 亲和优先** → **角色优先级** → **最低观众负载（`subscribers`）** → 最新心跳。
- **优雅排空（Graceful Drain）**：升级或维护前调用 `POST /api/v1/cluster/drain?drain=true`（恢复传 `drain=false`），节点立即通过心跳通知集群停止向其调度新回源，实现滚动升级零中断。
