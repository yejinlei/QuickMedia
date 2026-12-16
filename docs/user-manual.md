# QuickMedia 用户手册

> 版本：v0.3.0 | 适配二进制：`cmd/quickmedia` 单文件 | 架构细节见 `architecture-manual.md`

---

## 目录

1. [快速上手](#1-快速上手)
2. [运行参数与配置文件](#2-运行参数与配置文件)
3. [协议全景](#3-协议全景)
4. [推拉流工作流](#4-推拉流工作流)
5. [推流案例（FFmpeg）](#5-推流案例ffmpeg)
6. [拉流案例](#6-拉流案例)
7. [完整应用场景](#7-完整应用场景)
8. [安全策略](#8-安全策略)
9. [Web 控制台与 API](#9-web-控制台与-api)
10. [性能与部署](#10-性能与部署)
11. [常见问题](#11-常见问题)

---

## 1. 快速上手

### 1.1 编译

```bash
go build ./cmd/quickmedia
GOOS=linux GOARCH=amd64 go build -o quickmedia-linux ./cmd/quickmedia
GOOS=windows GOARCH=amd64 go build -o quickmedia.exe ./cmd/quickmedia
```

### 1.2 启动

```bash
# 默认: RTSP :8554 / RTMP :1935 / HTTP :8080 / SRT :9000
./quickmedia

# 关键参数覆盖
./quickmedia -rtsp :18554 -http :18080 -segdur 2s

# 读取 JSON 配置
./quickmedia -config config.json
```

### 1.3 推 → 拉 快速验证

```mermaid
flowchart LR
    A[FFmpeg 测试源] -->|RTSP TCP| B[(QuickMedia<br/>:8554 / :8080)]
    B -->|HLS| C[iPhone / Safari]
    B -->|HTTP-FLV| D[WebMSE<br/>mpegts.js]
    B -->|DASH| E[智能 TV]
    B -->|RTSP| F[VLC]

    style A fill:#ff9966
    style B fill:#66b3ff,stroke:#0066cc,stroke-width:2px
    style C fill:#99cc99
    style D fill:#99cc99
    style E fill:#99cc99
    style F fill:#99cc99
```

```bash
# 终端 1: 推
ffmpeg -re -f lavfi -i testsrc2=size=640x360:rate=25 \
  -c:v libx264 -preset veryfast -bf 0 -g 50 -an \
  -f rtsp -rtsp_transport tcp rtsp://127.0.0.1:8554/demo

# 终端 2: 拉 HLS
ffmpeg -i http://127.0.0.1:8080/live/demo/index.m3u8 -t 10 -f null -

# 终端 2 (Web): 访问内置 Demo
# 浏览器打开 http://127.0.0.1:8080/demo/
```

---

## 2. 运行参数与配置文件

QuickMedia 的配置有两种方式：命令行 flag（优先级高）和 JSON 配置文件（`-config` 指定）。两者字段一一对应。

### 2.1 命令行参数总表

#### 监听端口与协议

| 参数 | 默认 | 说明 |
|------|------|------|
| `-rtsp` | `:8554` | RTSP/TCP 控制端口 |
| `-rtsp-cert`, `-rtsp-key` | （空） | PEM 证书/密钥 → 启用 RTSPS |
| `-rtmp` | `:1935` | RTMP 监听地址 |
| `-rtmp-cert`, `-rtmp-key` | （空） | 启用 RTMPS |
| `-http` | `:8080` | HTTP（HLS/DASH/FLV/TS/API/控制台） |
| `-rtp` | `:8000` | UDP RTP even 端口 |
| `-rtcp` | `:8001` | UDP RTCP（默认 RTP+1） |
| `-srt` | `:9000` | SRT Listener UDP；空字符串禁用 |
| `-srt-latency` | `120ms` | SRT ARQ 窗口 |

#### 分片与 HLS

| 参数 | 默认 | 说明 |
|------|------|------|
| `-segdur` | `1s` | HLS / DASH 分片时长 |
| `-segcount` | `4` | HLS 保留分片数 |
| `-hlspath` | `/live/` | HLS HTTP 挂点前缀 |
| `-hlsdir` | （空=RAM） | 分片落盘目录 |
| `-llhls` | `false` | Low-Latency HLS (fMP4/CMAF) |
| `-fmp4hls` | `false` | 分片 MP4 (CMAF 2.0) HLS；H.265/AV1 需此或 `-llhls` |
| `-ring` | `512` | 每订阅者队列深度 |

#### 路径生命周期

| 参数 | 默认 | 说明 |
|------|------|------|
| `-retain` | `5s` | 发布者离开后路径保留 |
| `-heartbeat` | `10s` | 慢消费者超时 |
| `-recdir` | `./recordings` | MP4 录像 + `/vod/` 回放目录 |

#### WebRTC

| 参数 | 默认 | 说明 |
|------|------|------|
| `-stun` | （空） | STUN URL；空则仅 host candidates |
| `-webtoken` | （空） | Bearer Token |
| `-wheppath` | `/whep` | WHEP（播放）HTTP 路径 |
| `-whippath` | `/whip` | WHIP（发布）HTTP 路径 |

#### 集群

| 参数 | 默认 | 说明 |
|------|------|------|
| `-node-id` | （自动） | 集群节点 ID |
| `-cluster-peers` | （空） | Peer HTTP 地址，逗号分隔 |

#### 其他

| 参数 | 默认 | 说明 |
|------|------|------|
| `-security-file` | （空） | 安全策略持久化 JSON |
| `-config` | （空） | JSON 配置文件 |
| `-scenecut` | （空） | 逗号分隔路径，对其做场景切分（空禁用） |
| `-scenecut-threshold` | `4s` | 关键帧 PTS 间隔超过该值判定为场景切换 |
| `-scenecut-max` | `5m` | 单段最长时长硬上限（静态画面也强制切段） |
| `-rec-max-bytes` | `0` | 录像目录最大字节数（如 `8GiB`）；`0` 禁用 |
| `-rec-max-files` | `0` | 录像目录最大文件数；`0` 禁用 |
| `-hls-max-bytes` | `0` | HLS 段目录最大字节数（仅 `-hlsdir` 非空时生效）；`0` 禁用 |
| `-quota-interval` | `1m` | 磁盘配额修剪扫描间隔 |
| `-log-format` | `text` | 结构化日志格式：`text` 或 `json` |
| `-log-level` | `info` | 日志级别：`debug`、`info`、`warn`、`error` |
| `-request-id` | `true` | 为每个请求生成并输出请求级关联 ID（`X-Request-Id`） |

### 2.2 JSON 配置文件

命令行 flag 和 JSON 文件字段一一对应，JSON 字段名采用 `snake_case`：

```jsonc
// config.json — 完整字段表
{
  // === 监听 ===
  "rtsp_addr":     ":8554",           // -rtsp
  "rtmp_addr":     ":1935",           // -rtmp
  "http_addr":     ":8080",           // -http
  "rtp_addr":      ":8000",           // -rtp
  "rtcp_addr":     ":8001",           // -rtcp
  "srt_addr":      ":9000",           // -srt

  // === 分片 / HLS ===
  "segment_dur":    "2s",             // -segdur  字符串形式的 duration
  "segment_count":  4,                // -segcount
  "hls_path":       "/live/",         // -hlspath
  "hls_dir":        "",               // -hlsdir
  "ll_hls":         false,            // -llhls
  "ring_size":      512,              // -ring

  // === 路径生命周期 ===
  "retain_window":    "5s",           // -retain
  "heartbeat":        "10s",          // -heartbeat
  "record_dir":       "./recordings", // -recdir

  // === 磁盘配额 ===
  "rec_max_bytes":  "8GiB",           // -rec-max-bytes  字节上限（支持 KB/MiB/GiB 等）
  "rec_max_files":  500,              // -rec-max-files  文件数上限
  "hls_max_bytes":  "2GiB",           // -hls-max-bytes  HLS 段目录字节上限
  "quota_interval": "1m",             // -quota-interval 修剪扫描间隔

  // === 日志与链路追踪 ===
  "log_format":     "text",           // -log-format  text / json
  "log_level":      "info",           // -log-level  debug/info/warn/error
  "request_id":     true,             // -request-id  请求级关联 ID 开关

  // === WebRTC ===
  "stun_server":      "",             // -stun
  "webrtc_token":     "",             // -webtoken
  "whip_path":        "/whip",        // -whippath
  "whep_path":        "/whep",        // -wheppath

  // === 集群 ===
  "node_id":          "node-a",       // -node-id
  "cluster_peers":    "10.0.0.2:18080,10.0.0.3:18080",  // -cluster-peers

  // === 安全 ===
  "security_file":    "./security.json"   // -security-file
}
```

启动时优先读取 JSON，命令行 flag 覆盖同名字段：

```bash
# 读配置文件 + 覆盖一个端口
./quickmedia -config config.json -http :18080
```

### 2.3 security.json（热更新）

运行中修改几秒内自动加载：

```jsonc
// security.json
{
  // === 推拉流 CIDR 白名单 ===
  // IPv4/IPv6 CIDR; "0.0.0.0/0" 代表全部; 空数组 = 拒绝全部
  "allow_publish":   ["10.0.0.0/8", "192.168.1.0/24"],
  "allow_subscribe": ["0.0.0.0/0"],

  // === 推拉流 Token ===
  // 空数组 = 不校验; 多个 token 任选其一
  "publish_tokens":   ["secret-publish-1234"],
  "subscribe_tokens": ["secret-sub-5678"],

  // === 细粒度: 按 path 匹配 ===
  // 优先于 allow_publish/subscribe 和 *_tokens
  "paths": [
    {
      "match":      "cctv-*",
      "allow_ip":   ["192.168.1.0/24"],
      "tokens":     ["cctv-only-token"]
    }
  ]
}
```

Token 在 URL 中传递：

```bash
# RTSP: query 或 userinfo (FFmpeg 5.1+)
ffmpeg ... -f rtsp "rtsp://host:8554/cctv01?token=cctv-only-token"
ffmpeg ... -f rtsp "rtsp://token:cctv-only-token@host:8554/cctv01"

# HTTP: query
curl "http://host:8080/live/cctv01/index.m3u8?token=cctv-only-token"
# Token 自动传播到所有 .ts / .m4s 分片
```

---

## 3. 协议全景

### 3.1 推拉流协议矩阵

```mermaid
flowchart LR
    subgraph 推流协议
        RTSP["RTSP/TCP :8554"]
        RTMP["RTMP :1935"]
        SRT["SRT :9000"]
        WHIP["WebRTC /whip"]
    end

    subgraph QuickMedia
        MGR["Path Manager"]
        REG["Codec Registry"]
        RING["Ring Buffer<br/>(零拷贝)"]
        PULL["kernel/pull 注册表<br/>8 种原生拉流"]
    end

    subgraph 拉流协议
        HLS["HLS /live/..."]
        DASH["DASH /dash/..."]
        FLV["HTTP-FLV"]
        TS["HTTP-TS /ts/..."]
        FMP4["HTTP-fMP4"]
        WHEP["WebRTC /whep"]
    end

    RTSP --> MGR
    RTMP --> MGR
    SRT --> MGR
    WHIP --> MGR
    MGR --> RING
    RING --> REG
    REG --> HLS
    REG --> DASH
    REG --> FLV
    REG --> TS
    REG --> FMP4
    REG --> WHEP
    PULL --> MGR

    style RTSP fill:#ff9966
    style RTMP fill:#ff9966
    style SRT fill:#ff9966
    style WHIP fill:#ff9966
    style HLS fill:#99cc99
    style DASH fill:#99cc99
    style FLV fill:#99cc99
    style TS fill:#99cc99
    style FMP4 fill:#99cc99
    style WHEP fill:#99cc99
    style MGR fill:#66b3ff,stroke:#0066cc,stroke-width:2px
    style REG fill:#66b3ff,stroke:#0066cc,stroke-width:2px
    style RING fill:#66b3ff,stroke:#0066cc,stroke-width:2px
    style PULL fill:#66b3ff,stroke:#0066cc,stroke-width:2px
```

**主动拉流（pull）**：QuickMedia 原生支持以下协议从远端**拉**流，无需 ffmpeg 中转（详见[第 6 节](#6-拉流案例)）：

| 协议 | Scheme | 说明 |
|------|--------|------|
| RTSP | `rtsp://` | 标准 RTSP 拉流 |
| RTMP | `rtmp://` | 标准 RTMP 拉流 |
| SRT | `srt://` | Caller 模式拨号拉流 |
| RIST | `rist://` | 拨号拉流（含 NACK 重传） |
| WebRTC | `webrtc://` | WHEP 拉流 |
| MoQ | `moq://` | Media over QUIC 拉流 |
| UDP | `udp://` | UDP MPEG-TS 监听 |
| GB/T 28181 | `gb28181://` | SIP REGISTER + INVITE + PS-over-RTP |

### 3.2 编解码支持

| | 容器 | RTP | 备注 |
|---|---|---|---|
| **H.264** | ✅ AVCC | ✅ | 全链路 |
| **AAC** | ✅ RFC 3640 | ✅ | 音视频双轨 |
| **Opus** | ✅ | ✅ | WebRTC |
| **H.265 (HEVC)** | ⚠️ fMP4/LL-HLS | ⚠️ 部分 | RFC 7798 RTP；WebRTC 播放/发布已支持，HLS 需 `-fmp4hls` 或 `-llhls`（MPEG-TS 变体仅 H.264） |

### 3.3 URL 路径约定

Manager 内部 path key 决定 URL 匹配：

```
Manager "demo"         → /demo.flv, /ts/demo, /live/demo/index.m3u8, /dash/demo/manifest.mpd
Manager "live/camera"  → /live/camera.flv, /live/live/camera/index.m3u8  ← 双 live/ 前缀
```

推流 URL 与 Manager key 的映射：

```
rtsp://host:8554/demo       → "demo"
rtsp://host:8554/live/cam   → "live/cam"
rtmp://host:1935/live/cam   → "live/cam"    (live = RTMP app name)
srt://host:9000?r=live/cam  → "live/cam"
```

**建议**：推流用单段 key（`demo`、`cctv-01`、`room1`），避免双挂载前缀。

---

## 4. 推拉流工作流

### 4.1 推流注册时序

```mermaid
sequenceDiagram
    participant FFmpeg
    participant RTSP as RTSP Server
    participant MGR as Path Manager
    participant CODEC as Codec Registry
    participant BUF as Ring Buffer

    FFmpeg->>RTSP: OPTIONS / DESCRIBE<br/>(Basic/Digest 认证)
    RTSP-->>FFmpeg: 200 OK + Track 信息
    FFmpeg->>RTSP: SETUP track1 + Transport
    RTSP->>MGR: Create("demo", [track1])
    MGR->>CODEC: Register H.264/AAC track
    CODEC-->>MGR: codecID + timescale
    MGR->>BUF: NewSubscriber() ready
    BUF-->>MGR: ✅
    MGR-->>RTSP: Ready
    RTSP-->>FFmpeg: 200 OK
    FFmpeg->>RTSP: RECORD + RTP 发送
    RTSP->>BUF: Write(unit) per NAL / per AU
    Note over BUF: 零拷贝 Ring Buffer
```

### 4.2 HTTP 拉流分片惰性启动

```mermaid
sequenceDiagram
    participant Player
    participant HTTP as HTTP Handler
    participant SEG as Segmenter (lazy)
    participant MGR as Path Manager
    participant BUF as Ring Buffer

    Player->>HTTP: GET /dash/demo/chunk-1.m4s
    HTTP->>SEG: Start / 等待分片就绪
    SEG->>MGR: Subscribe("demo")
    MGR->>BUF: Subscribe()
    BUF-->>MGR: 流数据到达后 ready
    loop 每个分片边界
        BUF->>SEG: Flush → mux CMAF
    end
    SEG->>HTTP: segment.data (bytes)
    HTTP-->>Player: 200 OK + 分片

    Note over SEG,BUF: Segmenter 是惰性的 —— 第一个 HTTP 拉流者到来才启动<br/>Idle 超时后自动释放
```

---

## 5. 推流案例（FFmpeg）

所有示例用 `-re -f lavfi` 伪实时源。生产换 `-i your.mp4` 或物理采集。

### 5.1 RTSP

```bash
# H.264 纯视频
ffmpeg -re -f lavfi -i testsrc2=size=1280x720:rate=25 \
  -c:v libx264 -preset veryfast -bf 0 -g 50 -keyint_min 50 -an \
  -f rtsp -rtsp_transport tcp rtsp://127.0.0.1:8554/camera01

# H.264 + AAC 音视频
ffmpeg -re \
  -f lavfi -i testsrc2=size=1280x720:rate=25 \
  -f lavfi -i sine=frequency=440:sample_rate=48000 \
  -c:v libx264 -preset veryfast -bf 0 -g 50 \
  -c:a aac -b:a 128k -ar 48000 -ac 2 \
  -f rtsp -rtsp_transport tcp rtsp://127.0.0.1:8554/camera01

# 带 Token
ffmpeg ... -f rtsp -rtsp_transport tcp "rtsp://token:secret123@host:8554/camera01"
```

### 5.2 RTMP

```bash
ffmpeg -re -f lavfi -i testsrc2=size=1280x720:rate=25 \
  -c:v libx264 -preset veryfast -bf 0 -g 50 -an \
  -f flv rtmp://127.0.0.1:1935/live/room01
```

### 5.3 SRT (Caller → Listener)

```bash
ffmpeg -re -f lavfi -i testsrc2=size=1280x720:rate=25 \
  -c:v libx264 -preset veryfast -bf 0 -g 50 \
  -f mpegts "srt://127.0.0.1:9000?streamid=#!::r=edge01,m=publish"
```

### 5.4 关键推流参数

| 参数 | 建议 | 原因 |
|------|------|------|
| `-bf 0` | **必加** | 无 B 帧 → PTS=DTS，分片不回退 |
| `-g segdur*fps` | 必加 | 关键帧间隔 ≤ 分片时长 |
| `-keyint_min same` | 必加 | 防止 GOP 被打破 |
| `-rtsp_transport tcp` | **必加** | UDP 丢包破碎 AU |
| `-preset veryfast` | 平衡 | live 优先编码速度 |

---

## 6. 拉流案例

### 6.1 HTTP 拉流（播放器）

```bash
# HTTP-FLV 低延迟拉
ffmpeg -hide_banner -loglevel info -i http://127.0.0.1:8080/camera01.flv -t 10 -f null -

# HLS
ffmpeg -hide_banner -i http://127.0.0.1:8080/live/camera01/index.m3u8 -t 10 -f null -

# DASH
ffmpeg -hide_banner -i http://127.0.0.1:8080/dash/camera01/manifest.mpd -t 10 -f null -

# HTTP-MPEGTS
ffmpeg -i http://127.0.0.1:8080/ts/camera01 -f null -

# 带 Token (自动传播到分片)
ffmpeg -i "http://host:8080/live/camera01/index.m3u8?token=secret123" -f null -
```

### 6.2 原生主动拉流（QuickMedia 从远端拉）

QuickMedia 自身可**主动**从远端拉流，全程零 ffmpeg 中转：直接建立协议会话、拆包、重组，把拉到的码流注入本地路径。通过 `/api/v1/pulls` 管理（见 [9.2](#92-control-api)）。

> **鉴权**：`/api/v1/pulls` 属管理面，需 admin token（`?token=...` 或 `Authorization: Bearer ...`，见 [8.1](#81-三层安全热更新)）。以下示例为简洁省略 token。

#### 协议与 URL 一览

| 协议 | Scheme 示例 | 必填参数 | 可选参数 |
|------|-------------|----------|----------|
| RTSP | `rtsp://host:554/live/cam` | — | 标准 RTSP URL |
| RTMP | `rtmp://host:1935/live/cam` | — | 标准 RTMP URL |
| SRT | `srt://host:9000?streamid=read:live/a` | — | `streamid`（默认 `read:<path>`）、`latency`（毫秒） |
| RIST | `rist://host:5000` | — | — |
| WebRTC | `webrtc://host:8080?path=live/a` | `path` | userinfo 作 Bearer 凭据 |
| MoQ | `moq://host:8080?path=live/a` | `path` | userinfo 作 Bearer 凭据 |
| UDP | `udp://:5000` | host:port | MPEG-TS 监听 |
| GB/T 28181 | `gb28181://host:5060?deviceid=...&domain=...&channel=...&password=...` | `deviceid`、`domain` | `channel`、`catalog`、`password`、`realm`、`username` |

#### 各协议示例

**RTSP 拉流**（拉摄像机源进 QuickMedia，自动发布到本地路径 `cctv01`）：

```bash
curl -X POST http://127.0.0.1:8080/api/v1/pulls \
  -H "Content-Type: application/json" \
  -d '{"path": "cctv01", "source": "rtsp://192.168.1.101:554/stream1"}'
```

**RTMP 拉流**：

```bash
curl -X POST http://127.0.0.1:8080/api/v1/pulls \
  -H "Content-Type: application/json" \
  -d '{"path": "room01", "source": "rtmp://upstream:1935/live/room01"}'
```

**SRT 拉流**（Caller 拨号，`streamid` 缺省为 `read:<path>`）：

```bash
curl -X POST http://127.0.0.1:8080/api/v1/pulls \
  -H "Content-Type: application/json" \
  -d '{"path": "edge01", "source": "srt://upstream:9000?streamid=read:edge01"}'
```

**RIST 拉流**（拨号 + 自动 NACK 重传）：

```bash
curl -X POST http://127.0.0.1:8080/api/v1/pulls \
  -H "Content-Type: application/json" \
  -d '{"path": "remote01", "source": "rist://upstream:5000"}'
```

**WebRTC 拉流**（WHEP；上游鉴权可用 userinfo 携带）：

```bash
curl -X POST http://127.0.0.1:8080/api/v1/pulls \
  -H "Content-Type: application/json" \
  -d '{"path": "cam01", "source": "webrtc://upstream:8080?path=live/cam01"}'
# 带凭据: webrtc://user:pass@upstream:8080?path=live/cam01
```

**MoQ 拉流**（Media over QUIC）：

```bash
curl -X POST http://127.0.0.1:8080/api/v1/pulls \
  -H "Content-Type: application/json" \
  -d '{"path": "moq01", "source": "moq://upstream:8080?path=live/moq01"}'
```

**UDP MPEG-TS 监听**（被动收流，`udp://` 的 "pull" 即监听）：

```bash
curl -X POST http://127.0.0.1:8080/api/v1/pulls \
  -H "Content-Type: application/json" \
  -d '{"path": "ts01", "source": "udp://:5000"}'
```

**GB/T 28181 拉流**（平台侧 UAC：REGISTER 注册 → INVITE 视频通道 → 收 PS-over-RTP）：

```bash
curl -X POST http://127.0.0.1:8080/api/v1/pulls \
  -H "Content-Type: application/json" \
  -d '{
    "path": "gb-cam01",
    "source": "gb28181://192.168.1.20:5060?deviceid=34020000002000000001&domain=34020000002000000000&channel=34020000001320000001&password=123456"
  }'
```

> **说明**：`deviceid` 是 QuickMedia 自身的平台 ID（SIP From），`domain` 是设备的 SIP 域（设备 server ID），`channel` 是待拉取视频通道（SIP To），`password` 用于 GB/T 28181 digest（`MD5(password + realm + deviceID)`）。仅 H.264/H.265/AAC 受支持。

#### 管理

```bash
# 查看所有拉流任务与状态（credentials 自动脱敏）
curl http://127.0.0.1:8080/api/v1/pulls

# 删除/停止
curl -X DELETE "http://127.0.0.1:8080/api/v1/pulls?path=cctv01"
```

断线自动重连（2s 退避）。

---

## 7. 完整应用场景

每个场景给出**问题描述 + 部署图 + QuickMedia 命令 + FFmpeg 推/拉示例**。内部架构（Ring Buffer、Peer Mesh、Unit 零拷贝）见 `architecture-manual.md`。

### 7.1 局域网 CCTV 转发

> **问题**：多台网络摄像机的 RTSP 源统一进 QuickMedia，自动分发给 VLC、浏览器 HLS、iOS。避免每台客户端直连摄像机造成带宽爆炸。

```mermaid
flowchart LR
    CCTV1["Camera 1<br/>rtsp://192.168.1.101"]
    CCTV2["Camera 2<br/>rtsp://192.168.1.102"]
    CCTV3["Camera 3<br/>rtsp://192.168.1.103"]

    subgraph QuickMedia Server
        direction TB
        PULL_IN["原生拉流<br/>RTSP / GB28181"]
        HTTP_OUT["HTTP :18080"]
    end

    iOS[iPhone<br/>HLS]
    Browser[Chrome<br/>HTTP-FLV]
    VLC[VLC<br/>RTSP]

    CCTV1 --> PULL_IN
    CCTV2 --> PULL_IN
    CCTV3 --> PULL_IN
    PULL_IN --> HTTP_OUT
    HTTP_OUT --> iOS
    HTTP_OUT --> Browser
    PULL_IN --> VLC
```

```bash
# 启动
./quickmedia -http :18080 -segdur 2s

# 每台摄像机由 QuickMedia 自己拉进（原生 RTSP 拉流，无 ffmpeg 中转）
curl -X POST http://127.0.0.1:18080/api/v1/pulls -H "Content-Type: application/json" \
  -d '{"path": "cctv01", "source": "rtsp://192.168.1.101:554/stream1"}'
curl -X POST http://127.0.0.1:18080/api/v1/pulls -H "Content-Type: application/json" \
  -d '{"path": "cctv02", "source": "rtsp://192.168.1.102:554/stream1"}'

# 或从其他协议拉（GB/T 28181 设备直接拉，无需 SDK 中转）
curl -X POST http://127.0.0.1:18080/api/v1/pulls -H "Content-Type: application/json" \
  -d '{"path": "cctv03", "source": "gb28181://192.168.1.20:5060?deviceid=34020000002000000001&domain=34020000002000000000&channel=34020000001320000003&password=123456"}'

# API 批量查看
curl -s http://127.0.0.1:18080/api/v1/paths | python3 -m json.tool

# 浏览器直接看 CCTV1: http://server:18080/demo/
# iOS Safari: http://server:18080/live/cctv01/index.m3u8
```

### 7.2 互联网直播分发（多协议覆盖）

> **问题**：一份推流覆盖 Apple 设备（HLS）、Android/WebMSE（HTTP-FLV）、智能 TV（DASH）、桌面 VLC（RTSP）。

```mermaid
flowchart TD
    A[FFmpeg 推流<br/>rtsp://server:18554/show/main] --> QM[(QuickMedia)]
    QM -->|HLS<br/>/live/show/main| B[iPhone / Safari]
    QM -->|HTTP-FLV<br/>/show/main.flv| C[Android / Chrome]
    QM -->|DASH<br/>/dash/show/main| D[智能 TV]
    QM -->|RTSP<br/>rtsp://| E[VLC / OBS]
    QM -->|SRT<br/>:9000| F[公网冗余链路]

    style A fill:#ff9966
    style QM fill:#66b3ff,stroke:#0066cc,stroke-width:2px
    style B fill:#99cc99
    style C fill:#99cc99
    style D fill:#99cc99
    style E fill:#99cc99
    style F fill:#99cc99
```

```bash
# 启动
./quickmedia -rtsp :18554 -http :18080 -srt :9000 -segdur 2s

# 推 1080p
ffmpeg -re -f lavfi -i testsrc2=size=1920x1080:rate=30 \
  -f lavfi -i sine=frequency=440:sample_rate=48000 \
  -c:v libx264 -preset veryfast -bf 0 -g 60 -keyint_min 60 -b:v 4M \
  -c:a aac -b:a 128k \
  -f rtsp -rtsp_transport tcp rtsp://your-server:18554/show/main
```

### 7.3 低延迟实时互动（WebRTC WHIP/WHEP）

> **问题**：双端/多端亚秒级互动（视频会议、远程协作）。HTTP-FLV 可作降级拉流。

```mermaid
sequenceDiagram
    participant A as 浏览器 A (发布)
    participant QM as QuickMedia
    participant B as 浏览器 B (播放)

    A->>QM: POST /whip?path=room1 (SDP Offer)
    QM->>QM: Create path "room1" + WHIP track
    QM-->>A: 200 OK + SDP Answer
    A->>QM: WebRTC DTLS/RTP 媒体

    B->>QM: POST /whep?path=room1 (SDP Offer)
    QM->>QM: Subscribe "room1" (从 Ring Buffer)
    QM-->>B: 200 OK + SDP Answer
    QM->>B: WebRTC DTLS/RTP 媒体
```

```bash
# 启动 WebRTC + HTTP-FLV 降级
./quickmedia -http :18080 -webtoken secret123

# 浏览器端 (JavaScript)
const whipUrl = "http://server:18080/whip?path=room1&token=secret123";
const whepUrl = "http://server:18080/whep?path=room1&token=secret123";

# 降级: HTTP-FLV 始终可用
# http://server:18080/room1.flv
```

> **H.265 (HEVC) over WebRTC**：QuickMedia 接受 H.265 的 WHIP offer 和 WHEP 请求，并按 RFC 7798 打包/解包（单 NAL + FU type 49）。发布端从 `sprop-vps/sps/pps` 或首帧 in-band NAL 提取参数集；播放端以 `H265/90000` RTP 轨发送。需要浏览器/设备侧支持 H.265 解码（Safari、部分 Chrome 平台、原生 WebRTC 栈）。**注意**：此项已实现并附单元测试，但尚未经真实浏览器端到端验证——首次部署 HEVC 前请先用 ffmpeg 推 `libx265` 流到 WHIP 并用支持 HEVC 的播放器实测。

### 7.4 多路并发 + API 管理

> **问题**：批量推流（多路 CCTV / 直播间），用 API 统一管理。

```bash
# 批量推 10 路 (后台)
for i in $(seq 1 10); do
  ffmpeg -re -f lavfi -i "testsrc2=size=640x360:rate=25:rng_seed=$i" \
    -c:v libx264 -preset veryfast -bf 0 -g 50 -an \
    -f rtsp -rtsp_transport tcp rtsp://127.0.0.1:18554/batch/cam$i &
done

# 批量看
curl -s http://127.0.0.1:18080/api/v1/paths | jq '.paths[] | {Name, UnitsRead, Track: .Tracks[0].Codec}'

# 主动拉流代理 (QuickMedia 自己向远端拉，任意受支持协议)
curl -X POST http://127.0.0.1:18080/api/v1/pulls \
  -H "Content-Type: application/json" \
  -d '{"path": "external/cam01", "source": "rtsp://10.0.0.99:8554/remote-cam"}'

# 取消代理
curl -X DELETE "http://127.0.0.1:18080/api/v1/pulls?path=external/cam01"
```

### 7.5 SRT 跨公网稳定传输

> **问题**：公网丢包重传场景，SRT 比 RTMP/RTSP 更可靠拉进 QuickMedia。

```bash
# 源站 Caller → QuickMedia Listener
ffmpeg -re -f lavfi -i testsrc2=size=1280x720:rate=25 \
  -c:v libx264 -preset veryfast -bf 0 -g 50 \
  -f mpegts "srt://quickmedia-host:9000?streamid=#!::r=live/edge01,m=publish"
```

### 7.6 集群横向扩展（Peer Mesh）

> **问题**：多台 QuickMedia 节点，推到任意节点 → 所有节点可拉。内置 Singleflight 级联回源。

```mermaid
flowchart TB
    subgraph NodeA["Node A<br/>:18080"]
        PA[rtsp://A:18554/stream1]
    end
    subgraph NodeB["Node B<br/>:18080"]
        PB[浏览器拉 B 的 stream1]
    end
    subgraph NodeC["Node C<br/>:18080"]
        PC[浏览器拉 C 的 stream1]
    end

    PA --> NodeA
    NodeA <-->|Peer Mesh<br/>Sync Path + Singleflight| NodeB
    NodeA <--> NodeC
    NodeB --> PB
    NodeC --> PC

    style PA fill:#ff9966
    style PB fill:#99cc99
    style PC fill:#99cc99
    style NodeA fill:#66b3ff
    style NodeB fill:#66b3ff
    style NodeC fill:#66b3ff
```

```bash
# 所有节点启动时指定 peer
./quickmedia -http :18080 -node-id node-a -cluster-peers node-b:18080,node-c:18080
./quickmedia -http :18080 -node-id node-b -cluster-peers node-a:18080,node-c:18080
./quickmedia -http :18080 -node-id node-c -cluster-peers node-a:18080,node-b:18080
```

### 7.7 DVR 录像 + VOD 回放

```bash
# QuickMedia 带 -recdir
./quickmedia -recdir /data/recordings

# 启动录像 (API)
curl -X POST http://127.0.0.1:18080/api/v1/paths/camera01/record/start \
  -H "Content-Type: application/json" -d '{}'

# 停止录像
curl -X POST http://127.0.0.1:18080/api/v1/paths/camera01/record/stop

# 录像 MP4 直接回放
ffmpeg -i http://127.0.0.1:18080/vod/camera01/20261212-103000.mp4 -f null -
```

### 7.8 智能抽帧与场景切分

**问题**：把长直播变成"机器可理解的结构化流"——关键帧旁路供 AI 抽帧/事件检测，场景切分把连续画面拆成有意义片段，全程零重编码、绝不阻塞直播延迟。

```mermaid
flowchart TB
    subgraph Kernel["kernel/stream 广播路径"]
        Broadcast[Path.BroadcastUnit]
        Fan[订阅者扇出]
    end

    Broadcast --> Fan
    Broadcast -->|KeyTap 旁路<br/>严格非阻塞·独立副本| Tap[KeyTap 关键帧镜像]
    Tap --> Snap[抽帧/事件检测<br/>/api/v1/snap]

    Broadcast -->|独立订阅| Sub[stream.SubscriptionImpl]
    Sub -->|完整码流| Cutter[SceneCutter]
    Cutter -->|PTS 间隔阈值判定| Rotate{场景边界?}
    Rotate -->|否| Seg[写当前片段]
    Rotate -->|是| Rot2[ffmpeg -c copy 收尾旧段<br/>开启新段 scene-NNNN.mp4]

    style Broadcast fill:#ff9966
    style Tap fill:#99cc99
    style Cutter fill:#99cc99
```

```bash
# 启动即对 live/a、live/b 做场景切分
./quickmedia -recdir /data/recordings \
  -scenecut live/a,live/b \
  -scenecut-threshold 4s -scenecut-max 5m

# 运行中启停（Agent 运维面）
curl -X POST "http://127.0.0.1:18080/api/v1/scenecut/live/a?action=start&threshold=4s&max=5m"
curl -X POST "http://127.0.0.1:18080/api/v1/scenecut/live/a?action=stop"

# 查看运行中的切分任务与指标
curl http://127.0.0.1:18080/api/v1/scenecut
curl -s http://127.0.0.1:18080/metrics | grep scenecut
```

片段写于 `<recdir>/scenes/<path>/scene-NNNN.mp4`（每个 path 独立子目录，命名互不冲突）。

### 7.9 磁盘配额（HLS / DVR 防写满）

**问题**：一台一直录像/切分的机器最终会写满磁盘，且失败模式是静默的——HLS 继续写段、DVR 继续滚动，没人知道盒子没空间了。磁盘配额按**字节 + 文件数双上限**定期修剪，oldest-first 删最旧保最新。

```bash
./quickmedia -recdir /data/recordings \
  -rec-max-bytes 8GiB -rec-max-files 500 \
  -hls-max-bytes 2GiB -quota-interval 1m

# 查看水位（bytes / max_bytes，1.0 = 满）
curl http://127.0.0.1:18080/api/v1/quota

# 立即强制修剪（不等下一个 tick，运维动作，admin 门控）
curl -X POST http://127.0.0.1:18080/api/v1/quota
```

关键行为：
- **grace 保护**：mtime 在 60s 内的文件视为"正在写"（ffmpeg 段/滚动录像只在关闭时才有最终 mtime），**永不删除**。
- **只删旧文件**：oldest-first + 从最新往回贪心保留，超配额时删掉的是最旧媒体。
- **遥测反映修剪后状态**：`files`/`bytes` 是修剪后的存量，不显示"已修剪但仍超限"的矛盾。
- **默认零改动**：任一 cap 未配置即该维度不启用；全部未配置则配额整体关闭，不起 goroutine。

指标：`quickmedia_quota_files{dir}`、`quickmedia_quota_bytes{dir}`、`quickmedia_quota_watermark{dir}`、`quickmedia_quota_removed_total{dir}`。

### 7.10 背压可观测

**问题**：慢消费者拖垮直播。丢帧不再只算发布侧，订阅者环溢出与丢弃策略的**订阅侧**丢失被逐路径汇聚，慢消费者驱逐单独计数。

```bash
curl -s http://127.0.0.1:18080/metrics | grep -E 'backpressured|evicted'
# quickmedia_path_units_backpressured_total{path="live/a"} 42
# quickmedia_path_subscribers_evicted_total{path="live/a"} 1
```

- `quickmedia_path_units_backpressured_total{path}`：订阅者因环满/丢弃策略丢失的单元数。
- `quickmedia_path_subscribers_evicted_total{path}`：背压策略驱逐的订阅者数（只计 `CancelRingFull`，不含主动取消）。
- 重连退避采用指数 + jitter（`ReconnectPolicy`），避免 N 个适配器同时重试的惊群。

### 7.11 Grafana 仪表盘

`deploy/grafana-dashboard.json`（schema 39，12 面板）一键导入。配置 Prometheus 数据源变量 `${DS_PROMETHEUS}`，模板变量 `instance` / `path` 支持多实例与多路径下拉。

```bash
# Grafana → Dashboards → Import → Upload deploy/grafana-dashboard.json
# 选择 Prometheus 数据源，Dashboard 即自动填充 12 个面板。
```

---

### 7.12 日志与请求级链路追踪

QuickMedia 默认以结构化 `slog` 输出到 stderr，标准库 `log` 也汇入同一处理器，因此所有历史日志行共享时间戳、级别与输出目标。格式与级别由 `-log-format` / `-log-level` 控制。

每个进入进程的请求都会获得一个请求级关联 ID（`request_id`），并通过 `X-Request-Id` 响应头回显。关键点在于：**这个 ID 跨越协议边界**——同一个发布源经 RTSP/RTMP/SRT/RIST 推入，再被 HLS/WebRTC/HTTP-FLV 拉走，各协议会话的日志行都携带同一个 `request_id`，从而可以用一条命令串起整条链路：

```bash
./quickmedia -log-format json -log-level info
# 日志示例（json 格式，字段已省略）：
# {"time":"...","level":"INFO","msg":"rtsp announce","request_id":"a1b2c3d4e5f60718","path":"cam01","remote":"192.168.1.10:5000"}
# {"time":"...","level":"INFO","msg":"http request","request_id":"a1b2c3d4e5f60718","method":"GET","path":"/live/cam01.m3u8"}
```

| 参数 | 默认 | 说明 |
|------|------|------|
| `-log-format` | `text` | 结构化格式：`text` 或 `json` |
| `-log-level` | `info` | 级别：`debug`、`info`、`warn`、`error` |
| `-request-id` | `true` | 请求级关联 ID 开关；关闭时热路径零开销 |

控制面请求（`/api/*`、`/metrics`、`/_cluster`、`/moq`）会记录访问日志；媒体面请求（每个 HLS 分片、长连接 FLV）只注入 ID 不刷访问日志，避免高频噪声淹没关键行。

---

## 8. 安全策略

### 8.1 三层安全（热更新）

| 层级 | 字段 | 说明 |
|------|------|------|
| CIDR 白名单 | `allow_publish`, `allow_subscribe` | 网络入口拦截 |
| Token 认证 | `publish_tokens`, `subscribe_tokens` | query 或 userinfo 携带 |
| 路径细粒度 | `paths[].match` (glob) | 覆盖上面两层 |

### 8.2 RTSPS / RTMPS

```bash
./quickmedia \
  -rtsp-cert /etc/letsencrypt/live/host/fullchain.pem \
  -rtsp-key /etc/letsencrypt/live/host/privkey.pem \
  -rtmp-cert /etc/letsencrypt/live/host/fullchain.pem \
  -rtmp-key /etc/letsencrypt/live/host/privkey.pem
```

### 8.3 热更新

修改 `security.json` 后 5s 内生效，无需重启进程。

---

## 9. Web 控制台与 API

### 9.1 控制台

| 路径 | 说明 |
|------|------|
| `/demo/` | 多协议同屏（mpegts.js + DASH.js） |
| `/ui/` | 内嵌管理界面（路径列表、Token 管理） |
| `/metrics` | Prometheus 指标 |

### 9.2 Control API

```bash
# 活跃路径
curl http://127.0.0.1:8080/api/v1/paths

# 拉流代理 (原生多协议拉流，走 kernel/pull 注册表)
# 管理面需 admin token: ?token= 查询参数 或 Authorization: Bearer
curl -X POST http://127.0.0.1:8080/api/v1/pulls?token=ops-admin-key \
  -H "Content-Type: application/json" \
  -d '{"path": "external/cam01", "source": "rtsp://remote:18554/cam01"}'
curl -X DELETE "http://127.0.0.1:8080/api/v1/pulls?path=external/cam01&token=ops-admin-key"

# 列出所有拉流任务
curl "http://127.0.0.1:8080/api/v1/pulls?token=ops-admin-key"
# 响应: {"pulls":[{"path":"external/cam01","source":"rtsp://remote:18554/cam01",
#                 "status":"running","last_error":""}]}
#   status: connecting / running / reconnecting / failed
#   source 中的 passphrase 自动脱敏

# 录像控制
curl -X POST http://127.0.0.1:8080/api/v1/paths/cam01/record/start -d '{}'
curl -X POST http://127.0.0.1:8080/api/v1/paths/cam01/record/stop -d '{}'

# 场景切分（Agent 运维面，admin 门控）
curl http://127.0.0.1:8080/api/v1/scenecut
curl -X POST "http://127.0.0.1:8080/api/v1/scenecut/live/a?action=start&threshold=4s&max=5m"
curl -X POST "http://127.0.0.1:8080/api/v1/scenecut/live/a?action=stop"
```

---

## 10. 性能与部署

### 10.1 资源参考

| 场景 | CPU @ 4C | RAM | 带宽 |
|------|----------|-----|------|
| 1 路 720p 推 + 10 FLV 拉 | ~5% | ~50MB | 码率 × 10 |
| 1 路 1080p 推 + 50 HLS 拉 | ~8% | ~120MB | 码率 × 50 |
| 10 路 720p 推 + 每路 3 拉 | ~15% @ 8C | ~300MB | 码率 × 30 |

> QuickMedia 不做转码。CPU 花在 RTSP 拆包 / RTP 重组 / CMAF 封装，与并发数线性。

### 10.2 `-segdur` 与首帧延迟

| segdur | 首帧到可拉 | 适用 |
|--------|-----------|------|
| 1s | ~1-2s | 直播、低延迟 |
| 2s | ~2-3s | 默认 |
| 4s | ~4-5s | 省内存 |
| `-llhls` | <1s | Low-Latency HLS (CMAF) |

> **H.265/AV1 与 HLS 变体**：MPEG-TS 分片（默认 HLS）只承载 H.264 视频 + MPEG-4 音频，因为 MPEG-TS 没有地方放 H.265/AV1 的参数集。若向 HLS 路径推 H.265 或 AV1，请用 `-fmp4hls`（CMAF 2.0）或 `-llhls`（LL-HLS），否则服务器在构建 muxer 时即报错并给出该提示，不会把 gohlslib 的裸错误透给播放器。

### 10.3 Nginx 反代

```nginx
server {
  listen 80;
  server_name live.example.com;

  location ~ ^/(live|dash)/ {
    proxy_pass http://127.0.0.1:18080;
    proxy_http_version 1.1;
    proxy_buffering off;
    proxy_read_timeout 3600s;
  }
  location ~ \.flv$ {
    proxy_pass http://127.0.0.1:18080;
    proxy_buffering off;
    proxy_cache off;
    proxy_read_timeout 3600s;
  }
  location ~ ^/(whip|whep)/ {
    proxy_pass http://127.0.0.1:18080;
  }
}
```

### 10.4 systemd

```ini
[Unit]
Description=QuickMedia
After=network.target

[Service]
Type=simple
ExecStart=/opt/quickmedia/quickmedia \
  -config /etc/quickmedia/config.json \
  -security-file /etc/quickmedia/security.json
Restart=always
RestartSec=3
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
```

```bash
systemctl daemon-reload && systemctl enable --now quickmedia
```

---

## 11. 常见问题

| # | 问题 | 排查 |
|---|------|------|
| 1 | 推流成功但 HTTP 拉不到 | ① `/api/v1/paths` 的 `Name` 与 HTTP 路径是否匹配 ② `-g`/`-keyint_min` 是否设了 ③ HLS/DASH 分片首次需等 `segdur` 秒 |
| 2 | DASH "negative fragment number" | 旧版 SegmentTimeline 问题，新版已用真实分片数据构建，更新即可 |
| 3 | HTTP-FLV 很快断 | Nginx 反代需 `proxy_buffering off` |
| 4 | "au length mismatch" | 用 `-rtsp_transport tcp`（UDP 丢包破碎 AU） |
| 5 | Token 如何传 + 分片安全 | 主 playlist 带 `?token=xxx`，QuickMedia 自动追加到所有 `.ts`/`.m4s` 分片 |
| 6 | 浏览器播放 | Safari 原生 HLS；Chrome/Edge 用 hls.js / dash.js / mpegts.js；`/demo/` 已集成 |
| 7 | H.265 / HEVC | container 层有 RFC 7798 RTP，MSE 封装未完整；WebRTC HEVC 需浏览器支持 |
| 8 | 多协议拉同一流 | 只推一份，QuickMedia 扇出，零额外开销 |
| 9 | API /paths 很慢 | 集群节点多了可关 cluster，或用 `/metrics` 排查 |
| 10 | 进程被 OOM 杀 | 加 `-segcount 4`（默认）、`-hlsdir` 把分片落盘、设 `-retain 5s` |

---

*完整架构（L0-L5 分层、Ring Buffer 零拷贝、Segmenter 生命周期、Peer Mesh Singleflight 级联）见 `docs/architecture-manual.md`。二进制入口 `cmd/quickmedia/main.go`。*


---

## 9. qmwasm 浏览器端 WebAssembly 媒体引擎使用手册

`qmwasm` 将 QuickMedia 的纯 Go 媒体容器层（TS / FLV 解析与封装、H.264 / H.265 比特流探测与 `avcC`/`hvcC` 构建）编译为 WebAssembly，可在浏览器内无后端直接运行。

- **在线体验页**：`https://yejinlei.github.io/QuickMedia/qmwasm.html`

### 9.1 编译与打包
```bash
cd qmwasm
# 1. 运行 Go 单元测试（含 H.264/H.265 探测与 TS/FLV 封装）
go test -v ./wasmexport/...

# 2. 编译压缩版 qmwasm.wasm
GOOS=js GOARCH=wasm go build -trimpath -ldflags="-s -w" -o qmwasm.wasm .

# 3. 打包生成浏览器单文件 Bundle（docs/qmwasm_bundle.js）
GO_RELEASE=$(go env GOROOT) node build_bundle.mjs
```

### 9.2 JavaScript API 参考（全局对象 `window.qmWasm`）

| 方法 | 参数 | 返回值 / 说明 |
| :--- | :--- | :--- |
| `qmWasm.version()` | 无 | 返回当前 `qmwasm` 版本号 |
| `qmWasm.parseTS(u8)` | `Uint8Array`（MPEG-TS 字节） | 返回 PES 数组 `[{ pid, pts, dts, streamId, data, key }]` |
| `qmWasm.parseFLV(u8)` | `Uint8Array`（FLV 字节） | 返回 FLV Tag 数组 `[{ type, data, key, config, audio }]` |
| `qmWasm.packTS(units)` / `muxTS(units)` | `Unit[]` | 将 H.264/H.265/AAC 单元封装为标准 188 字节 MPEG-TS `Uint8Array` |
| `qmWasm.muxFLV(units)` | `Unit[]` | 封装为完整 FLV（H.264）或 Enhanced-FLV `hvc1`（H.265）`Uint8Array` |
| `qmWasm.probeCodec(u8, hint?)` | `Uint8Array`, `"h264"\|"h265"` | 自动提取 VPS/SPS/PPS、关键帧标记、WebCodecs `codec` 字符串及 `avcC`/`hvcC` `description` |
| `qmWasm.annexBToLengthPrefixed(u8)` | `Uint8Array` | Annex-B 转 4 字节长度前缀（AVCC/HVCC，供 WebCodecs 解码） |
| `qmWasm.lengthPrefixedToAnnexB(u8)` | `Uint8Array` | AVCC/HVCC 转 Annex-B（供 MPEG-TS 封装） |

### 9.3 浏览器接入 H.264 / H.265 WebCodecs 示例
```javascript
// 1. 探测本地或拉流得到的 H.264 / H.265 关键帧
const info = qmWasm.probeCodec(annexBBytes);
// info.codec: "h264" 或 "h265"
// info.webcodecs: "avc1.640028" 或 "hvc1.1.6.L93.B0"
// info.description: Uint8Array (avcC 或 hvcC)

// 2. 配置浏览器硬件 VideoDecoder
const decoder = new VideoDecoder({
  output: (frame) => { ctx.drawImage(frame, 0, 0); frame.close(); },
  error: (e) => console.error(e),
});
decoder.configure({ codec: info.webcodecs, description: info.description });

// 3. 转换为长度前缀格式送入解码
const chunkData = qmWasm.annexBToLengthPrefixed(annexBBytes);
decoder.decode(new EncodedVideoChunk({
  type: info.isKey ? 'key' : 'delta',
  timestamp: 0,
  data: chunkData,
}));
```


---

## 节点角色、地域亲和与优雅排空命令

```bash
# 源站节点（北京区）
./quickmedia -node-id node-a -role origin -region cn-beijing \
  -http :8080 -rtsp :8554 -cluster-peers 10.0.0.12:8080

# 边缘分发节点（北京区，优先回源同区 origin）
./quickmedia -node-id node-b -role edge -region cn-beijing \
  -http :8080 -rtsp :8554 -cluster-peers 10.0.0.11:8080

# 查看集群节点角色、地域与排空状态
curl http://127.0.0.1:8080/api/v1/cluster

# 滚动升级前开启优雅排空（集群立即停止向该节点调度新回源）
curl -X POST "http://127.0.0.1:8080/api/v1/cluster/drain?drain=true"

# 维护完成后恢复服务
curl -X POST "http://127.0.0.1:8080/api/v1/cluster/drain?drain=false"
```


---

## AI Agent (`qm-mcp`) 与机器视觉巡检 (`qm-vision`)

### 1. 接入 AI Agent（标准 MCP Server）
通过 `qm component -host <ip> install qm-mcp` 安装，或本机编译 `go build ./cmd/qm-mcp`，在 Claude / Cursor / Antigravity MCP 配置中添加：

```json
{
  "mcpServers": {
    "quickmedia": {
      "command": "/opt/quickmedia/qm-mcp",
      "args": ["-endpoint", "http://127.0.0.1:8080"]
    }
  }
}
```
支持工具：`qm_list_streams`、`qm_snapshot`（原生 `image/jpeg` 多模态画面返回）、`qm_pull_stream`、`qm_cluster_status`、`qm_drain_node`、`qm_scenecut`。

### 2. 部署机器视觉巡检 Worker（`qm-vision`）
推荐部署在 `-role worker` 节点上，与直播主路径隔离：

```bash
# 一键安装
qm component -host 10.0.0.13 install qm-vision

# 零 GPU 黑屏/遮挡巡检 + 接入本地 Ollama / Qwen-VL / GPT-4o 异常自动录像
./qm-vision -quickmedia http://10.0.0.11:8080 -paths live/cam1,live/cam2 \
  -interval 5s -auto-record \
  -vlm-url http://127.0.0.1:11434/v1/chat/completions -vlm-model qwen2.5vl
```


---

## Webhook 事件总线、无人观看自动停流与 S3/OSS 云端归档

### 1. Webhook 事件回调与无人观看超时自动停流
```bash
# 无人观看 30s 自动触发 on_stream_none_reader 并停止上游拉流代理
./quickmedia \
  -webhook-url http://127.0.0.1:9999/hooks/quickmedia \
  -webhook-secret my-hmac-secret \
  -none-reader-timeout 30s \
  -auto-stop-pull=true
```
支持事件：`on_publish`、`on_unpublish`、`on_stream_none_reader`、`on_record_mp4`（配置 `-webhook-secret` 时请求头自动携带 `X-QM-Signature: sha256=...`）。

### 2. S3 / 阿里云 OSS / MinIO 异步录像归档（纯 Go SigV4）
```bash
# 录像完成后自动异步上传至 S3/OSS/MinIO，上传成功后可选删除本地文件并触发 on_record_mp4 回调
./quickmedia -recdir ./recordings \
  -s3-endpoint https://oss-cn-beijing.aliyuncs.com \
  -s3-bucket my-media-bucket \
  -s3-region cn-beijing \
  -s3-access-key AKIA... \
  -s3-secret-key ... \
  -s3-prefix quickmedia/ \
  -s3-delete-local=true
```
