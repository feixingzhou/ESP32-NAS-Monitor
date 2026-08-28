# ESP32 NAS Monitor

面向 ESP32-GOGO 的 UGOS Pro / Debian NAS 按需监控采集端。它以 Docker 运行在 NAS 上，通过一个经 HTTP Basic Authentication 保护的 WebSocket 端点向开发板发送状态数据。

采集端没有客户端时只监听，不读取系统状态；开发板进入 NAS 应用后建立连接，服务端每秒采集并推送一次。最后一个客户端断开即停止；异常断线时，120 秒未收到心跳也会停止。

## 指标与行为

- CPU 使用率：读取 `/proc/stat` 的两次采样差值。
- 内存使用率：读取 `/proc/meminfo` 的 `MemAvailable`。
- CPU 温度：读取宿主机 `/sys` 中的 CPU 温度传感器。
- 风扇转速：UGOS 优先读取 `/proc/it86/fan`（与系统 `hwmonitor` 相同的转速来源），其他设备回退到标准 `hwmon` 节点。
- 网络：读取指定接口（默认 `eth0`）的上下行字节计数。
- 磁盘：对最多六个独立卷的挂载路径执行 `statfs`，只读取文件系统容量。
- 协议：`GET /api/v1/stream`，WSS + HTTP Basic Authentication，当前 JSON `v=2`（旧客户端可忽略新增字段）。

容量采集不会扫描文件、读取 SMART、访问原始块设备，也不会唤醒已休眠的硬盘。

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
cmd/nas-monitor/statfs_linux.go 卷容量采集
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

3. 在 `.env` 中设置高强度账号密码与六个卷的实际挂载路径。使用 `findmnt` 核对路径；若自动识别的温度传感器不是 CPU 温度，在 `CPU_TEMP_PATH` 中指定正确的 `/host/sys/.../temp` 文件。UGOS 会自动使用 `/host/proc/it86/fan`；若需覆盖风扇来源，可用 `FAN_RPM_PATH` 指定具体节点。
4. 启动：

   ```sh
   docker compose pull
   docker compose up -d
   ```

   首次升级到 `v1.5.1` 时，建议强制重建容器，使 `user` 和 capability 配置同时生效：

   ```sh
   docker compose pull
   docker compose up -d --force-recreate
   ```

5. 使用 Lucky 将公网域名的 HTTPS/WSS 反向代理到 `http://127.0.0.1:8234`。请使用受信任的 TLS 证书，且不要直接将 8234 暴露到公网。

本机健康检查地址为 `http://127.0.0.1:8234/healthz`。开发板中填写的服务地址示例：

```text
wss://nas-monitor.example.com/api/v1/stream
```

## Compose 镜像

默认 Compose 使用阿里云镜像：

```text
crpi-v2dhwnd4hw43z94j.cn-hangzhou.personal.cr.aliyuncs.com/feixingzhou/nas_monitor:v1.5.1
```

如需从源代码本机构建，可执行：

```sh
docker compose build
docker compose up -d
```

部署后可验证运行时权限：

```sh
docker inspect esp32-nas-monitor \
  --format 'user={{.Config.User}} capadd={{json .HostConfig.CapAdd}} capdrop={{json .HostConfig.CapDrop}}'
```

预期包含 `user=0:0`、`DAC_OVERRIDE` 和 `ALL`。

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
