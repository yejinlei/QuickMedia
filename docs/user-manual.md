# QuickMedia 用户手册

> **QuickMedia** 是一款基于 Go 1.24+ 开发的单二进制、高性能、易扩展多协议流媒体服务器，聚焦**浏览器超低延迟播放**与**广电弱网传输**，支持多实例横向扩展与内嵌 Web 可观测管理控制台。

---

## 1. 快速开始

### 1.1 环境要求
- **Go 1.24+**（仅源码编译需要；编译产物为单二进制，零运行时外部依赖）
- **FFmpeg**（可选，用于推拉流测试及 AAC→Opus 轻量音频转码）

### 1.2 编译与运行
```bash
# 克隆仓库
git clone https://github.com/yejinlei/QuickMedia.git
cd QuickMedia

# 编译当前平台单二进制
go build -o quickmedia ./cmd/quickmedia

# 交叉编译 Linux amd64 静态二进制
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o quickmedia-linux ./cmd/quickmedia

# 启动默认服务
./quickmedia
```

启动后默认监听端口：
- **RTSP / RTSPS**：`:8554`（UDP RTP `:8000`，RTCP `:8001`）
- **RTMP / RTMPS**：`:1935`
- **SRT**：`:9000`（UDP）
- **HTTP（Web UI / WS-FLV / HTTP-FLV / HLS / WebRTC / API / Metrics）**：`:8080`

打开浏览器访问 **`http://127.0.0.1:8080/ui/`** 即可进入可观测与管理控制台。

---

## 2. 命令行参数参考

| 参数 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `-rtsp` | `:8554` | RTSP 控制端口 |
| `-rtsp-cert` / `-rtsp-key` | 空 | PEM 证书与私钥，配置后同端口启用 **RTSPS** |
| `-rtp` / `-rtcp` | `:8000` / `:8001` | RTSP UDP RTP/RTCP 端口 |
| `-rtmp` | `:1935` | RTMP 监听端口 |
| `-rtmp-cert` / `-rtmp-key` | 空 | PEM 证书与私钥，配置后同端口启用 **RTMPS** |
| `-srt` | `:9000` | SRT UDP 监听地址（留空禁用 SRT） |
| `-srt-latency` | `120ms` | SRT ARQ 弱网抗丢包延迟窗口 |
| `-http` | `:8080` | HTTP 统一监听地址（UI/FLV/WS-FLV/HLS/WebRTC/API/Metrics） |
| `-hlsdir` | 空 | HLS 切片目录（留空使用内存存储） |
| `-hlspath` | `/live/` | HLS 挂载路径前缀 |
| `-segdur` / `-segcount` | `1s` / `4` | HLS 切片时长与保留切片数 |
| `-llhls` | `false` | 启用 **LL-HLS（fMP4/CMAF，200ms part）** |
| `-wheppath` / `-whippath` | `/whep` / `/whip` | WebRTC 拉流/推流信令端点 |
| `-stun` | 空 | WebRTC STUN 服务器地址（如指向 QuickRelay） |
| `-webtoken` | 空 | WebRTC Bearer 鉴权令牌 |
| `-ring` | `512` | 单订阅者环形队列深度 |
| `-retain` | `5s` | 发布者断开后的路径保留窗口 |
| `-heartbeat` | `10s` | 慢消费者超时时间 |
| `-node-id` | 自动生成 | 集群节点唯一标识 |
| `-cluster-peers` | 空 | 逗号分隔的集群 Peer HTTP 地址（如 `10.0.0.2:8080,10.0.0.3:8080`） |
| `-security-file` | 空 | 可选 JSON 文件路径，用于持久化安全策略（重启自动加载） |

---

## 3. 多协议推流与拉流指南

### 3.1 广电弱网推流（SRT）
```bash
# FFmpeg 通过 SRT 推流（兼容 publish:<path> 或 #!::r=<path>,m=publish）
ffmpeg -re -i input.mp4 -c:v libx264 -preset ultrafast -tune zerolatency -c:a aac \
  -f mpegts "srt://127.0.0.1:9000?streamid=publish:live/cam1&latency=120000"

# FFplay 通过 SRT 拉流
ffplay "srt://127.0.0.1:9000?streamid=read:live/cam1"
```

### 3.2 RTSP / RTMP 推拉流
```bash
# FFmpeg RTSP TCP 推流
ffmpeg -re -f lavfi -i testsrc=size=1280x720:rate=25 -c:v libx264 -preset ultrafast -tune zerolatency -g 25 \
  -f rtsp -rtsp_transport tcp rtsp://127.0.0.1:8554/live/cam1

# FFmpeg RTMP 推流
ffmpeg -re -i input.mp4 -c copy -f flv rtmp://127.0.0.1:1935/live/cam1

# RTSP / RTMP 拉流
ffplay rtsp://127.0.0.1:8554/live/cam1
ffplay rtmp://127.0.0.1:1935/live/cam1
```

### 3.3 浏览器超低延迟播放
- **WS-FLV**（配合 `mpegts.js` / `flv.js`，毫秒级首屏）：`ws://127.0.0.1:8080/live/cam1.flv`
- **HTTP-FLV**：`http://127.0.0.1:8080/live/cam1.flv`
- **HLS / LL-HLS**：`http://127.0.0.1:8080/live/cam1/index.m3u8`（启动加 `-llhls` 切换 fMP4 低延迟切片）
- **WebRTC (WHEP / WHIP)**：
  - 拉流：`POST http://127.0.0.1:8080/whep?path=live/cam1`（Body 为 SDP Offer）
  - 推流：`POST http://127.0.0.1:8080/whip?path=live/cam1`（Body 为 SDP Offer）
- **MoQ (Media-over-QUIC 对象流)**：
  - 拉流：`GET http://127.0.0.1:8080/moq?path=live/cam1`（兼容 HTTP/2 & HTTP/3 流式传输，支持安全 Token 鉴权）
- **HTTP-TS / WS-TS**：
  - HTTP-TS：`http://127.0.0.1:8080/ts/live/cam1.ts`
  - WS-TS：`ws://127.0.0.1:8080/ts/live/cam1.ts`
- **MPEG-DASH / HTTP-fMP4**：
  - DASH 清单：`http://127.0.0.1:8080/dash/live/cam1/manifest.mpd`
  - HTTP-fMP4：`http://127.0.0.1:8080/fmp4/live/cam1.mp4`

---

## 4. 多实例横向扩展（A 节点推流 → B 节点拉流）

QuickMedia 内置零外部依赖的 **Peer Mesh**，只需配置 `-node-id` 与 `-cluster-peers` 即可组网：

```bash
# 节点 A（推流源站）
./quickmedia -node-id node-a -http :8080 -rtsp :8554 -rtmp :1935 -srt :9000 -cluster-peers 127.0.0.1:8081

# 节点 B（边缘节点）
./quickmedia -node-id node-b -http :8081 -rtsp :8555 -rtmp :1936 -srt :9001 -cluster-peers 127.0.0.1:8080
```

向节点 A 推流 `rtsp://127.0.0.1:8554/demo` 后，播放器可直接向节点 B 拉流 `http://127.0.0.1:8081/demo.flv`（或 WS-FLV）。节点 B 会自动发现源站 A、发起单路合并回源（Singleflight）并在本地扇出。

---

## 5. 可观测、管理控制台与安全访问控制

### 5.1 内嵌 Web 控制台与多协议播放 Demo
- **管理控制台**（`http://<host>:8080/ui/`）：全局可观测大盘、实时吞吐趋势图、活跃流一键预览与复制地址、主动拉流代理管理、集群节点拓扑、安全策略热配置。
- **多协议同屏播放 Demo**（`http://<host>:8080/demo/`）：支持同屏对比播放 WebRTC (WHEP)、WS-FLV、HTTP-FLV、HLS，自动列出在线流并统计各协议首屏耗时（TTFF）。

### 5.2 Control API 与 Prometheus
- `GET /api/v1/health`：健康检查与运行时长
- `GET /api/v1/paths`：当前活跃流与吞吐统计
- `GET /api/v1/cluster`：集群节点与流目录状态
- `GET / POST / DELETE /api/v1/pulls`：动态管理常驻主动拉流代理（SRT Caller / UDP MPEG-TS，支持断线自动重连）
- `GET / PUT /api/v1/security`：查询与热更新安全策略（统一作用于 HTTP-FLV / WS-FLV / HLS / SRT，配置 `-security-file` 可持久化落盘）
- `GET /api/v1/recordings`：列出所有已录制的标准 MP4 文件
- `GET /vod/<filename>.mp4`：标准 MP4 点播（原生支持 HTTP Range Seek 拖动进度条）
- `GET /api/v1/snap?path=<name>`：实时抽帧截图（返回 `image/jpeg`）
- `GET /metrics`：标准 Prometheus 指标（含活跃流、订阅者、吞吐、丢帧、安全拦截、Goroutine 数）

### 5.3 安全策略示例（API 热更新）
```bash
curl -X PUT http://127.0.0.1:8080/api/v1/security \
  -H "Content-Type: application/json" \
  -d '{
    "publish_tokens": ["studio-cam-01"],
    "play_tokens": ["viewer-key-01"],
    "allow_ips": ["127.0.0.1", "192.168.1.0/24"],
    "deny_ips": ["192.168.1.99"]
  }'
```
开启后，客户端需携带 `?token=viewer-key-01` 或 `Authorization: Bearer viewer-key-01` 才可拉流。

---

## 6. 测试与验证命令
```bash
# 运行架构分层门禁
bash tools/lint/archgate.sh

# 运行全量单元测试与 FFmpeg 端到端集成测试
go test ./...

# 运行 100/500 路零拷贝扇出与 TS 透传性能基准
go test -run=^$ -bench='BenchmarkFanout|BenchmarkTSPassthrough|BenchmarkCluster' -benchmem ./kernel/path ./adapters/mpegts ./cluster
```

---

## 7. 容器化与生态联合部署

### 7.1 Docker Compose 一键启动双节点集群 + Prometheus
```bash
docker compose up -d --build
# Node A 控制台: http://127.0.0.1:8080/ui/
# Node B 控制台: http://127.0.0.1:8081/ui/
# Prometheus:    http://127.0.0.1:9090/
```

### 7.2 使用 JSON 配置文件启动
```bash
cp config.example.json quickmedia.json
./quickmedia -config quickmedia.json
```

### 7.3 三项目生态联合编排（QuickMedia + QuickRelay + QuickMeet）
```bash
docker compose -f deploy/docker-compose.ecosystem.yml up -d --build
```
