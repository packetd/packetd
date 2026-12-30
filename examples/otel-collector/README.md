# 本机验证 OTLP 持久队列

示例使用相同版本的两个 Collector。packetd 通过 OTLP/HTTP 发给 collector，后者通过持久队列转交 backend。backend 将结果写入本机 JSON Lines 文件，便于核对 ID。只对本机开放接收端和 Collector 自监控端口。请使用合成数据，目录中会保留跟踪内容。

在当前目录运行以下命令，需 Docker Compose。

```sh
export PACKETD_OTEL_DIR="$(mktemp -d)"
export PACKETD_OTEL_USER="$(id -u):$(id -g)"
mkdir -p "$PACKETD_OTEL_DIR/queue" "$PACKETD_OTEL_DIR/backend"
docker compose up -d
```

将 [packetd 参考配置](../../cmd/static/packetd.reference.yaml) 中的 `exporter.traces.enabled` 改为 `true`，`endpoint` 设为 `http://127.0.0.1:4318/v1/traces`。确保为所测协议启用 `roundtripstotraces`。如有端口冲突，可在启动前设置 `PACKETD_OTLP_PORT` 和 `PACKETD_TELEMETRY_PORT`。

- `docker compose stop backend` 后发起测试调用。通过 `curl -fsS http://127.0.0.1:8888/metrics | grep otelcol_exporter_queue` 观察积压。
- `docker compose up -d backend` 后核对 `$PACKETD_OTEL_DIR/backend/traces.jsonl`。`docker compose down` 只清理容器和网络，数据目录保留在宿主机。
- 运行仓库根目录下的 `make test-collector` 可在独立临时目录和随机回环端口自动验证队列饱和、强制重启、按 ID 恢复和只读存储故障。

`PACKETD_QUEUE_REQUESTS` 默认 1024，单位为 OTLP 请求，区别于 packetd 的 Span 队列。示例启用逐次同步写入，重试最长 10 分钟。应按业务流量规划独立磁盘配额，监控空间、拒收和排队时间。队列只保护已经持久化的请求。发送前退出、重试耗尽、容量不足或存储故障仍可能导致丢失，回执丢失也可能导致重复。生产环境请另行配置后端、TLS、鉴权与保留策略。
