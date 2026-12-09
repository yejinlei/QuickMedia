# QuickMedia

高性能、易扩展的 Go 1.24+ 单二进制多协议流媒体服务器。主流多媒体协议全内建，受授权/专有协议以进程外网关方式接入。

## 当前状态

- **M0 骨架已完成**：L0 (`memory/`)、L1 (`transport/`)、L2 (`container/`)、L3 (`adapters/`)、L5 (`kernel/`) 分层落位，架构门禁 `tools/lint/archgate.sh` 强制单向依赖。
- **已内建协议**：RTSP / RTSPS、RTMP / RTMPS、HTTP-FLV、HLS、WebRTC (WHIP/WHEP)。
- **已内建编解码与封装**：H.264、AAC、Opus、AnnexB、FLV、MPEG-TS。
- **M1 推进中（聚焦：浏览器超低延迟 + 广电弱网）**：补齐 SRT、MPEG-TS (UDP/组播/Unix)、WS-FLV、LL-HLS、Control API / Prometheus 与性能压测基线。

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
