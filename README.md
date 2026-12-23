# ESP32 NAS Monitor

面向 ESP32-GOGO 的 UGOS Pro / Debian NAS 按需监控采集端。它以 Docker 运行在 NAS 上，通过一个经 HTTP Basic Authentication 保护的 WebSocket 端点向开发板发送状态数据。

采集端没有客户端时只监听，不读取系统状态；开发板进入 NAS 应用后建立连接，服务端每秒采集并推送一次。最后一个客户端断开即停止；异常断线时，120 秒未收到心跳也会停止。

## 指标与行为

- CPU 使用率：读取 `/proc/stat` 的两次采样差值。
- 内存使用率：读取 `/proc/meminfo` 的 `MemAvailable`。
- CPU 温度：读取宿主机 `/sys` 中的 CPU 温度传感器。
- 风扇转速：UGOS 优先读取 `/proc/it86/fan`（与系统 `hwmonitor` 相同的转速来源），其他设备回退到标准 `hwmon` 节点。
- 网络：读取指定接口（默认 `eth0`）的上下行字节计数。
- 磁盘：自动识别内置卷（`/volumeN`）和外接盘（`/mnt/@ext/*`）的真实挂载点，对最多六个独立文件系统执行 `statfs`，只读取文件系统容量。
- 协议：`GET /api/v1/stream`，WSS + HTTP Basic Authentication，当前 JSON `v=2`（旧客户端可忽略新增字段）。

容量采集不会扫描文件、读取 SMART 或访问原始块设备；是否影响休眠需在实际文件系统驱动上验证。

## InfluxDB 历史写入（可选）

监控可以把每秒采样额外写入 InfluxDB v2，供 Grafana 出历史曲线。这是旁路输出：不填相关环境变量时，进程完全不发起写请求，行为与原版一致。

- **启用条件**：`INFLUXDB_URL`、`INFLUXDB_TOKEN`、`INFLUXDB_BUCKET` 三个环境变量都非空。
- **数据点**：measurement 为 `nas_metrics`；系统级字段（`cpu` / `mem` / `cpu_temp` / `cpu_mhz` / `mem_total_bytes` / `mem_available_bytes` / `fan_rpm` / `lan1_rx_bps` / `lan1_tx_bps`）带 `host` tag；磁盘字段（`used_pct` / `online` / `total_bytes` / `available_bytes`）额外带 `disk` tag（`disk1`…`disk6`）。
- **稳定主机标识**：启用写入时，`NAS_INFLUX_HOST` 为必填项，必须是固定的 NAS 名称（例如 `ugreen-nas`），不能留空、也不要填 Docker 容器 hostname。这样容器重建、镜像升级或容器 ID 改变都不会把数据拆成新的 `host`。已有历史数据时，应填写其原有的 `host` 值。
- **独立采样器**：开启写入后会启动一个**常驻采样器**，与推送给 ESP32 的 WebSocket 采样互不干扰、各自维护差值状态。这样即使开发板不在线，Grafana 也能看到连续历史。磁盘容量仍只通过 `statfs` 读取；外接文件系统是否影响休眠需实测。
- **非阻塞**：写入走带缓冲 channel + 独立 goroutine，InfluxDB 不可达时直接丢弃、不堆积、不拖慢采样循环。
- **最小权限**：仅用标准库 HTTP 客户端，不新增端口、不新增 capability，复用现有容器网络出网即可。

示例 `.env`：

```text
INFLUXDB_URL=http://192.168.31.220:8086
INFLUXDB_TOKEN=nas-write-token
INFLUXDB_ORG=home
INFLUXDB_BUCKET=nas
NAS_INFLUX_HOST=ugreen-nas
```

若仪表盘已有旧数据，请先在 InfluxDB Data Explorer 执行下列查询，找出原有值，然后将该值原样填入 NAS 的 `.env`。例如本机此前的旧值是 `UGOS Pro : 26377298c9bd`，就应填写 `NAS_INFLUX_HOST=UGOS Pro : 26377298c9bd`：

```flux
import "influxdata/influxdb/schema"
schema.tagValues(bucket: "NAS Monitor", tag: "host", predicate: (r) => r._measurement == "nas_metrics", start: 0)
```

`v1.7.0` 镜像已包含 InfluxDB 写入与固定 host 校验。启用 InfluxDB 时必须填写 `NAS_INFLUX_HOST`，否则服务会拒绝启动并在日志中说明原因，避免悄悄产生新的时序。

## UGOS 风扇转速与最小权限

UGOS 的系统 `hwmonitor` 从 `/proc/it86/fan` 读取转速，内容形如 `sysfan1 speed:1218`。部分机型将该节点暴露为仅写权限（例如 `--w--w--w-`）：普通容器用户不能读取，且在移除全部 Linux capabilities 后，root 也无法绕过该权限位。

`compose.yaml` 已采用最小权限配置：以 `0:0` 运行、根文件系统和宿主机 `/proc` 均只读、移除全部 capabilities，仅补回 `DAC_OVERRIDE` 用于读取该节点。**不要启用 Docker privileged 模式，也不要添加其他 capabilities。**

如果通过 UGOS 的图形界面而非 Compose 创建容器，请设置：

```text
User: 0:0
CapAdd: DAC_OVERRIDE
CapDrop: ALL
Privileged: false
```

## 项目结构

```text
cmd/nas-monitor/main.go         WebSocket、认证、采集和心跳
cmd/nas-monitor/mounts.go       挂载表解析、自动发现与去重
cmd/nas-monitor/mounts_test.go  挂载解析与 UGOS 布局单测
cmd/nas-monitor/statfs_linux.go 卷容量采集
cmd/nas-monitor/influx.go       InfluxDB v2 可选历史写入
Dockerfile                      最小 Go 容器镜像
compose.yaml                    UGOS / Docker Compose 部署模板
.env.example                    私密运行配置模板
```

## 部署到 UGOS Pro

1. 将仓库复制或克隆到 NAS。
2. 创建本地配置文件：

   ```sh
   cp .env.example .env
   ```

3. 在 `.env` 中设置高强度账号密码、启用 InfluxDB 时固定的 `NAS_INFLUX_HOST`。若自动识别的温度传感器不是 CPU 温度，在 `CPU_TEMP_PATH` 中指定正确的 `/host/sys/.../temp` 文件。UGOS 会自动使用 `/host/proc/it86/fan`；若需覆盖风扇来源，可用 `FAN_RPM_PATH` 指定具体节点。
4. 从 [GitHub Release v1.7.0](https://github.com/feixingzhou/ESP32-NAS-Monitor/releases/tag/v1.7.0) 下载 `esp32-nas-monitor-v1.7.0.tar`，在 UGOS Docker 界面“镜像 → 导入”，或执行：

   ```sh
   sudo docker load -i esp32-nas-monitor-v1.7.0.tar
   ```

5. 启动或重建容器（`compose.yaml` 使用本地镜像 `esp32-nas-monitor:v1.7.0`，`pull_policy: never`，不需要执行 `docker compose pull`）：

   ```sh
   docker compose up -d --force-recreate
   ```

6. 使用 Lucky 将公网域名的 HTTPS/WSS 反向代理到 `http://127.0.0.1:8234`。请使用受信任的 TLS 证书，且不要直接将 8234 暴露到公网。

本机健康检查地址为 `http://127.0.0.1:8234/healthz`。开发板中填写的服务地址示例：

```text
wss://nas-monitor.example.com/api/v1/stream
```

## Compose 镜像

`compose.yaml` 使用本地镜像，不从镜像仓库拉取：

```text
esp32-nas-monitor:v1.7.0
```

离线导出包 `esp32-nas-monitor-v1.7.0.tar`（linux/amd64，约 3.3 MB）作为 [v1.7.0 Release](https://github.com/feixingzhou/ESP32-NAS-Monitor/releases/tag/v1.7.0) 附件发布，不提交到 Git。在 NAS 上导入：

```sh
sudo docker load -i esp32-nas-monitor-v1.7.0.tar
```

或在 UGOS Docker 界面通过“镜像 → 导入”选择该 `.tar` 文件。该镜像包含 InfluxDB 历史写入、UGOS 风扇转速读取、最小权限配置及自动磁盘发现。重新构建并导出：

```sh
docker build --platform linux/amd64 --provenance=false --sbom=false -t esp32-nas-monitor:v1.7.0 .
docker save -o esp32-nas-monitor-v1.7.0.tar esp32-nas-monitor:v1.7.0
```

部署后可验证运行时权限：

```sh
docker inspect esp32-nas-monitor \
  --format 'user={{.Config.User}} capadd={{json .HostConfig.CapAdd}} capdrop={{json .HostConfig.CapDrop}}'
```

预期包含 `user=0:0`、`DAC_OVERRIDE` 和 `ALL`。

### 换盘与容量自动识别

UGOS Pro 自带卷由 btrfs 文件系统承载（`/volume1`、`/volume2`、`/volume3` 等），外接 NTFS 盘由系统挂载到 `/mnt/@ext/<硬盘标识>-p<N>`。这些挂载点都在内核挂载表里，`statfs` 读取的容量与 `df -B1` 一致。

采集器每次采样读取容器 `/proc/self/mountinfo`，并用只读挂载的宿主机挂载表 `/host/proc/1/mountinfo` 校验：只有同时出现在两边、设备号与文件系统根一致、且文件系统类型属于数据盘（ext2/3/4、btrfs、xfs、zfs、vfat、exfat、ntfs/fuseblk 等）的挂载点才会被采用。因此：

- 卷被卸载、硬盘被拔出后，`/volumeN` 或 `/mnt/@ext/<id>` 留下的空目录不会被当成磁盘，对应槽位报告 `online: false`；
- `/home` 与 `/volume2` 是同一 btrfs 文件系统的不同挂载，按设备号去重且不在自动匹配范围内；
- `@docker` overlay、系统分区（`/boot`、`/rootfs`、`/overlay`、`/ugreen`）不在筛选范围内。

默认自动匹配 `auto:/host/volumes/volume[0-9]*`（内置卷）与 `auto:/host/ext`（外接盘），按路径排序、按设备号去重，最多六卷，不足补离线槽位。可通过环境变量 `DISK_PATHS` 覆盖（1～6 项，`auto:<目录或glob>` 或固定容器内路径），一般无需设置。自动槽位代表当前排序后的卷，不代表永久物理盘身份；更换或增减卷可能使其 InfluxDB `disk` 序列接续另一卷，原有 tag 和字段保持兼容。容量是文件系统/卷级容量，RAID/多盘池组成的同一卷不会拆成多块物理盘容量；`lsblk` 只能看到物理盘总容量，没有文件系统级剩余空间。

Compose 不挂载宿主机根目录 `/`，只将 `/volume1`～`/volume6` 只读映射到 `/host/volumes/volumeN`，将外接盘父目录 `/mnt/@ext` 只读映射到 `/host/ext`（UGOS 默认存在这六个卷目录和 `/mnt/@ext`；若某台机器缺少某个目录，删除对应 volume 挂载行即可）。容器创建时已存在的 `/mnt/@ext` 子挂载会随递归绑定出现在 `/host/ext` 下；运行期间新插的外接盘需在 Docker 界面重启/重建一次容器后才会出现（当前未启用挂载传播，避免 UGOS 界面校验拒绝）。容器仍非特权，capability 不变，不要放宽为可写或 privileged。

读取挂载表不会访问磁盘文件。内置卷的 btrfs `statfs` 读取内存中的空间统计，通常不会唤醒机械盘；外接 `fuseblk`（NTFS）的 `statfs` 会经 FUSE 用户态驱动，是否触发磁盘 I/O 需实测。启用 InfluxDB 时独立采样器持续每秒采样并写库，否则仅在实时客户端连接时采样；如果启用 InfluxDB 且关心机械盘休眠，应把 InfluxDB 数据放在固态盘上。

部署配置可用 `docker compose config --quiet` 验证。需上 NAS 验证外接卷拔出、换盘、重新挂载、容量与 `df` 一致，以及重启容器后新外接盘能否出现。本机编译与单元测试不能代替这些验证。

## 协议示例

```json
{
  "v": 2,
  "ts": "2026-08-25T12:00:00Z",
  "cpu": 18.7,
  "mem": 42.1,
  "cpu_temp": 51.3,
  "cpu_mhz": 1800,
  "mem_total_bytes": 17179869184,
  "mem_available_bytes": 10485760000,
  "fan_rpm": 1218,
  "lan1": {"rx_bps": 125840, "tx_bps": 41820},
  "disks": [{
    "name": "disk1",
    "used_pct": 64.8,
    "online": true,
    "total_bytes": 4398046511104,
    "available_bytes": 1546188226560
  }]
}
```

首次帧的 `cpu` 可能为 `null`，因为 CPU 使用率需要连续两次 `/proc/stat` 样本计算。缺少 CPU 温度传感器时 `cpu_temp` 也会为 `null`。

## 安全与兼容性

- `.env` 已在 `.gitignore` 中，不应提交真实密码、域名或挂载路径。
- 仅在 WSS/TLS 反向代理后使用 HTTP Basic Authentication；不要通过明文 HTTP 暴露该接口。
- 当前与 ESP32-GOGO NAS 应用的 JSON 协议版本为 `v=2`；新增字段不影响只识别旧字段的客户端。

本项目采用 [MIT License](LICENSE)。
