# ESP32-NAS-monitor — 长期协作说明

本文是历史 Codex 会话与当前实现的脱敏长期摘要。旧讨论与后来决定冲突时，以当前实现和用户最后一次明确决定为准，不保存原始对话或运行凭据。

## 项目边界

- 这是运行在 UGOS Pro / Debian NAS 的 Go 采集端，给 ESP32-GOGO NAS 应用通过 `GET /api/v1/stream` 提供 WSS + HTTP Basic Auth 状态流。
- 协议当前为 JSON `v=2`。新增字段应向后兼容，不能改名、移除或改变现有字段含义而不同步更新 GOGO 客户端。
- 实时路径的合同是：有 WebSocket 客户端时每秒采样并推送，ESP32 约每 60 秒发 heartbeat；正常断开立即停止实时采集，异常连接在 120 秒无 heartbeat 后移除。没有客户端时实时路径只监听待命。
- 可选 InfluxDB 历史写入是上述按需规则的明确例外：启用时使用自己的常驻 1 Hz 采样器，即使 ESP32 离线也要保持连续历史；它不得影响 WSS 实时路径。

## 采集与数据安全

- 磁盘只通过 `statfs` 读取挂载点容量，不能遍历文件、读取 SMART 或直接访问块设备；目标是绝不唤醒休眠硬盘。默认自动发现容器内 `/host/volumes/volume[0-9]*` 与 `/host/ext` 下的真实数据挂载点，并用宿主机 `/host/proc/1/mountinfo` 校验；空目录、重复挂载和系统分区不得误报为磁盘。
- 指标优先来自稳定的 Linux 接口：CPU `/proc/stat`、内存 `/proc/meminfo` 的 `MemAvailable`、网络 `/proc/net/dev`、温度/频率 `/sys`、卷容量 `statfs`；不要依赖 UGOS 私有且未公开的 `taskmgr_serv` API。
- 数据合同包含 CPU、内存、CPU 温度、默认 `eth0` 的上下行和最多 6 个独立卷；扩展字段包含 CPU 频率、内存总量/可用量、风扇转速、卷总量/剩余量。部署时需核实实际网卡及挂载路径。
- InfluxDB 是可选旁路：仅当 URL、Token、Bucket 均非空时启用。写入使用独立常驻采样器与缓冲 channel，InfluxDB 故障应丢弃而非堆积或拖慢 WebSocket 采样。
- `nas_metrics` 的系统字段带 `host` tag，磁盘字段额外带 `disk` tag；更改 measurement/tag/field 前必须评估 GOGO-InfluxDB 仪表板兼容性。
- `.env` 包含账号、Token、域名和挂载路径，永不提交、输出到日志或写进文档示例；只维护 `.env.example`。

## 容器最小权限（不可放宽）

- `compose.yaml` 的主机 `/proc`、`/sys`、各磁盘挂载均只读；容器不使用 privileged 模式。
- 保持 `cap_drop: ALL`，仅因 UGOS `/proc/it86/fan` 的特殊权限添加 `DAC_OVERRIDE`；不要新增 capability。`read_only`、`no-new-privileges` 和端口仅绑定主机 8234 的约束同样保留。
- 服务容器内监听 8080，Compose 默认映射宿主机 8234。该入口只供受信任反向代理访问；若 Lucky 在另一容器，优先使用共享 Docker 网络，不要为方便直接暴露公网 8234。
- 默认 Compose 使用本地离线镜像 `esp32-nas-monitor:v1.7.0`（`pull_policy: never`），不从镜像仓库拉取；源码变更后重新执行 `docker build`/`docker save` 并把 `.tar` 作为 GitHub Release 附件发布，不要把 `.tar` 提交进 Git。Dockerfile 与 Compose 的用户设置有不同职责，修改时需一起审查。

## 验证与协作

- Go 改动至少执行 `go test ./...`（若存在测试）和 `go vet ./...`；部署改动使用 `docker compose config`，镜像改动执行 `docker compose build`。本机缺少运行时或 NAS 硬件时，明确说明未完成的验证。
- 部署端点不应直接暴露公网；通过可信 TLS/WSS 反向代理使用，并保留 Basic Auth。
- 较大的 WebSocket JSON 可能被拆成多个接收事件；ESP32 客户端必须按 FIN/分片重组完整消息后解析。扩大 payload 或改协议时必须同步回归这一点。
- 修改前检查 `git status`，保留用户未提交改动；除非明确要求，不要自动暂存、提交或推送。涉及协议、采样频率、主机权限或 Influx schema 的改动，要同步更新 README 与关联仓库说明。
