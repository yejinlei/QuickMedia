# QuickMedia

高性能、易扩展的 Go 1.24+ 单二进制多协议流媒体服务器。主流多媒体协议全内建，受授权/专有协议以进程外网关方式接入。

## 当前状态

- **M0 骨架已完成**：L0 (`memory/`)、L1 (`transport/`)、L2 (`container/`)、L3 (`adapters/`)、L5 (`kernel/`) 分层落位，架构门禁 `tools/lint/archgate.sh` 强制单向依赖。
- **已内建协议**：RTSP / RTSPS、RTMP / RTMPS（含 Enhanced-RTMP H.265/AV1）、HTTP-FLV / WS-FLV、HTTP-TS / WS-TS、HTTP-fMP4 (`/fmp4/`)、HLS / LL-HLS、MPEG-DASH (`/dash/`)、WebRTC (WHIP/WHEP)、SRT（Listener/Caller）、RIST（TR-06-1 NACK）、MPEG-TS（UDP/组播/TS 透传/Raw RTP）、MoQ（`/moq`）、GB/T 28181（RFC 3261 SIP 核心）。
- **已内建编解码与能力**：H.264、H.265 (HEVC)、AV1、AAC、Opus、G.711 (PCMA/PCMU)、实时流级 AAC→Opus 转码、标准 MP4 录像/点播/截图、动态主动拉流代理、多实例横向扩展（Peer Mesh + `Directory` 可插拔目录 + Singleflight 级联回源）。
- **可观测与管理**：内嵌 Web 控制台 (`/ui/`)、四协议同屏播放 Demo (`/demo/`)、Control API (`/api/v1/*`)、Prometheus (`/metrics`)、热更新安全策略（IP/CIDR + 推拉流 Token + 持久化）。

## 快速开始

```bash
# 编译
go build ./cmd/quickmedia

# 运行默认服务（RTSP :8554 / RTMP :1935 / HTTP :8080）
go run ./cmd/quickmedia

# 运行全量测试
go test ./...

# 运行架构分层门禁
bash tools/lint/archgate.sh
```

## 文档

- `docs/user-manual.md` — 用户手册（安装部署、命令行参数、多协议推拉流、多节点集群、Web 控制台与安全策略）。
- `docs/architecture-manual.md` — 架构手册（L0–L5 分层、Unit 零拷贝模型、插件注册表、Peer Mesh 集群与性能基线）。
- `docs/index.html` — 在线文档主页（GitHub Pages）。
