# QuickMedia 一键部署手册（tiup 式两段）

QuickMedia 提供与 TiDB tiup 相同的两段式一键安装模型。`qm` 是部署管理工具（类似 tiup），`install.sh` 是它的安装器。

## 模型总览

```
第 1 段  本机安装 qm
        curl -fsSL .../install.sh | bash

第 2 段  qm 通过 SSH 部署到远端
        qm component install <name> -host <ip>     # 单机单组件
        qm cluster deploy -f topology.yaml         # 多节点集群
```

与 tiup 的差异：QuickMedia 集群无中心依赖（无 PD/TiKV 等价物），节点靠 `-cluster-peers` 互连，所以 `qm cluster deploy` 只需逐节点 scp 二进制 + 下发配置 + systemd 启动，比 TiDB 集群轻量。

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

## 第 2 段：组件与集群

### 单机装一个组件

任何注册组件都可独立安装，媒体服务与可观测组件平级。

```bash
qm component install quickmedia   -host 10.0.0.11 -user root -ssh-key ~/.ssh/id_ed25519
qm component install prometheus   -host 10.0.0.11
qm component install grafana      -host 10.0.0.11
qm component install node_exporter -host 10.0.0.11
```

组件注册表（`qm component install` 可用的名称）：

| 组件 | 来源 | 说明 |
|------|------|------|
| `quickmedia` | 本项目 GitHub release | 媒体服务二进制 |
| `prometheus` | prometheus/prometheus | 抓取各节点 `/metrics` |
| `grafana` | dl.grafana.com | 内置 QuickMedia 仪表盘 |
| `node_exporter` | prometheus/node_exporter | 主机指标 |

列表 / 卸载：

```bash
qm component list -host 10.0.0.11
qm component uninstall prometheus -host 10.0.0.11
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

### 连接参数

所有 SSH 连接支持以下 flag（组件与集群子命令共用）：

| flag | 默认 | 说明 |
|------|------|------|
| `-host` | 必填 | 目标主机 |
| `-port` | `22` | SSH 端口 |
| `-user` | `root` | SSH 用户 |
| `-ssh-key` | `~/.ssh/id_ed25519` | 私钥路径 |
| `-insecure` | `false` | 跳过 host key 校验（不推荐） |

## 发布接线

`qm` 与 `quickmedia` 由同一个 GitHub Actions（`.github/workflows/release.yml`）在 tag 触发时构建并发布，产物命名 `qm-<GOOS>-<GOARCH>` 与 `quickmedia-<GOOS>-<GOARCH>`。`install.sh` 按当前平台匹配资产名，因此新 tag 发布后 `curl | bash` 自动取到对应平台的 qm。

## 架构约束

- `cmd/qm` 不 import kernel / adapters / container，与媒体服务解耦，可独立演进。
- 组件安装统一走 `cmd/qm/components.go` 的注册表，可观测组件因此是一等公民。
