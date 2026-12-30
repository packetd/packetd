# Observability

> 本文档描述了 packetd 程序输出的数据明细。

## RoundTrips

Roundtrip 是 packetd 定义的各种协议的结构体，以 HTTP 协议为例：

```go
// Request HTTP 请求
//
// 裁剪了 http.Request 部分字段 大部分字段语义保持一致
type Request struct {
	Host       string
	Port       uint16
	Method     string
	Header     http.Header
	Proto      string
	Path       string
	URL        string
	Scheme     string
	RemoteHost string
	Close      bool
	Size       int
	Chunked    bool
	Time       time.Time
}

// Response HTTP 响应
//
// 裁剪了 http.Response 部分字段 大部分字段语义保持一致
type Response struct {
	Host       string
	Port       uint16
	Header     http.Header
	Status     string
	StatusCode int
	Proto      string
	Close      bool
	Size       int
	Chunked    bool
	Time       time.Time
}
```

所有的协议定义均可在 [packetd/protocol](../protocol) 目录中找到，下面是所有协议 **JSON 序列化**后的样例展示：

* AMQP: [amqp.json](./roundtrips/amqp.json)
* DNS: [dns.json](./roundtrips/dns.json)
* gRPC [grpc.json](./roundtrips/grpc.json)
* HTTP: [http.json](./roundtrips/http.json)
* HTTP2: [http2.json](./roundtrips/http2.json)
* Kafka: [kafka.json](./roundtrips/kafka.json)
* MongoDB: [mongodb.json](./roundtrips/mongodb.json)
* MySQL: [mysql.json](./roundtrips/mysql.json)
* PostgreSQL: [postgresql.json](./roundtrips/postgresql.json)
* Redis: [redis.json](./roundtrips/redis.json)

### 输出隔离和过载

完成配对的记录先进入公共阻塞队列。`controller.roundTripQueueSize` 设置容量，`controller.roundTripWorkers` 设置消费协程数，分别设为 0 时沿用逻辑 CPU 数的两倍。多个协程不保证全局抓包顺序。`/metrics` 可查看 `packetd_roundtrip_queue_size` 和 `packetd_roundtrip_queue_capacity`。

默认继续同步写入文件或控制台。未启用本地输出且无人订阅时跳过 JSON 编码。两者同时启用时共用一次编码。`/watch` 最多允许 64 个同时订阅的客户端，超过返回 503。每个订阅者独立缓冲 10 条，满时只跳过该订阅者的新消息。观察 `packetd_watch_subscribers`、`packetd_watch_dropped_messages_total` 和 `packetd_roundtrip_encoding_errors_total`，后者按无法编码的记录计数。

下例适用于**允许本地文件缺行**的实时抓包。回放或审计时保留同步模式，或选择 `block` 并留足单行空间。

```yaml
exporter.roundtrips:
  enabled: true
  filename: packetd.jsonl
  async: true
  queueSize: 8192
  maxQueueBytes: 16777216
  queueFullPolicy: drop_newest
  batchSize: 256
  flushInterval: 100ms
```

- 异步模式由一个协程按入队顺序写出。达到批量条数、256 KiB、缓冲上限、最早一行等待时间或开始关闭时触发写入。单条超过批量字节数时单独写入。`flushInterval` 只限制凑批等待，不保证磁盘延迟或断电持久性。原有文件轮转参数继续生效。
- 队列同时限制待写条数和 JSON 字节数（含换行）。在途批次、队列元数据、正在编码的对象和订阅者持有的内容另计。单行超过整个字节上限时，即使 `block` 也会拒绝并计数。单行还应小于轮转文件上限。
- 默认 `block` 等待缓冲空间，慢写持续时可反向阻塞公共处理和抓包。`drop_newest` 只在 `async: true` 时有效，满时只丢本地输出的新行。其他出口若选择阻塞仍可拖慢抓包。正常关闭会排空队列。默认情况下，文件或标准输出的底层写入如果永久卡住，进程也会一直等待。
- 缓冲条数可按 `max(0, 峰值输入速率 − 故障期输出速率) × 需要吸收的秒数` 估算。每秒 2 万条、停写 250 ms 约需 5000 个槽位，平均每行 1 KiB 时仅排队正文约 4.9 MiB。恢复后的写入速率要高于输入速率才能清空积压。

`packetd_roundtrip_output_records_total` 的 `result` 区分 `written`、`queue_full`、`too_large` 和 `unconfirmed`。短写和错误按整个批次未确认计数，避免重放部分写入的内容。`packetd_roundtrip_output_queue_` 前缀的 `size`、`capacity`、`bytes`、`max_bytes`、`oldest_seconds` 表示当前积压和上限。`queue_wait_seconds` 记录出队时批次最老一行的等待，`packetd_roundtrip_output_write_seconds` 记录批次写入耗时。

命令行同样默认同步。可用 `packetd watch --proto 'http;8080' --console --roundtrips.async --roundtrips.queue-full-policy drop_newest` 启用异步控制台。用 `packetd watch --help` 查看容量、批量和等待时间选项。

### 停机时限与强制退出

在 agent 配置的顶层设置 `shutdownTimeout: 10s`，或使用 `packetd watch --proto 'http;8080' --console --shutdown-timeout 10s`。省略或设为 `0s` 时，进程继续等待正常排空。非零值需要时间单位，负数或无效时长会导致启动失败。该设置只在启动时读取，SIGHUP 重载不改变时限。

从首次收到 SIGINT（Ctrl+C）或 SIGTERM 开始，等待正在执行的重载、停止抓包、处理队列和关闭导出共用一次时限。`exporter.traces.timeout` 仍单独限制 OTLP 排空，延长进程时限不会延长它。直接调用 Go 的 `Controller.Stop()` 仍等待清理完成。

| 退出码 | 情况 |
| --- | --- |
| 0 | 正常完成停机。已丢弃、写入失败或未获远端确认的记录仍需查看日志和指标。 |
| 124 | 进程停机时限耗尽。 |
| 130 / 143 | 停机时再次收到 SIGINT / SIGTERM。即使时限为 0，也会强制退出。 |

强制退出可能丢失内存中的记录或留下未写完的行。进程尝试向标准错误写一行诊断，最多额外等待 25 ms。管道堵塞或读端关闭时可能看不到这行。为外部进程管理器的强制终止时间留出调度和诊断余量。

```text
packetd: forced shutdown reason=timeout queued_roundtrips=2 pending_json=4 pending_spans=0
```

`queued_roundtrips` 只统计公共队列内的记录。`pending_json` 包含等待入队、已排队和正在写入的 JSON 行。`pending_spans` 包含采样后尚未完成处理的 Span。三项为各阶段的瞬时读数，可能涉及同一笔请求，也不覆盖尚未入队的抓包数据，不能相加估算丢失量。

## Metrics

`/protocol/metrics` 在内存中生成完整快照，释放指标锁后发送。每份默认最多 32 MiB，默认同时允许 2 份，包括慢客户端持有的响应。可调整 `server.maxSnapshotBytes` 和 `server.maxConcurrentScrapes`，0 表示默认值，并发上限为 64，二者乘积最多 512 MiB。达到并发或大小限制时返回 503。未设置服务端超时时，协议指标端点的写入超时为 1 分钟。进程端点 `/metrics` 暴露最近一份完整快照大小 `packetd_metrics_snapshot_bytes` 和 `packetd_metrics_scrape_errors_total{reason="busy|size|write"}`。

Remote Write 在后台发送同一份压缩快照。只有 HTTP 2xx 表示接收，重定向和其他永久错误不重试。429、5xx 最多重试两次，使用带抖动的指数退避并尊重 Retry-After。发送与退避共享 `exporter.metrics.timeout`，关闭时取消。过期快照不会无限排队。使用 `packetd_remote_write_attempts_total` 区分接收、限流、服务端失败、拒绝和传输错误。该指标按尝试计数，重复发送可能遇到下游已处理过的样本。

Metrics 使用 Prometheus 命名风格，指标名称均以协议名称作为前缀，同时所有指标都有以下**公共维度**，下文不再赘述：

- client_address
- client_port
- server_address
- server_port

### AMQP

Metrics:
- amqp_requests_total
- amqp_request_duration_seconds
- amqp_request_body_bytes
- amqp_response_body_bytes

Labels: `queue_name` `class` `method`

### DNS

Metrics:
- amqp_requests_total
- amqp_request_duration_seconds
- amqp_request_body_bytes
- amqp_response_body_bytes

Labels: `question`

### gRPC

Metrics:
- grpc_requests_total
- grpc_request_duration_seconds
- grpc_request_body_bytes
- grpc_response_body_bytes

Labels: `service` `status_code` `grpc_status_code` `http_status_code`

`Response.Status` 保留 HTTP 状态。`Response.GRPCStatusCode` 和 `rpc.grpc.status_code` 使用 gRPC 状态。
例如 HTTP 200 配合 `grpc-status=7` 表示权限被拒绝，Span 标记为错误。缺少状态时按 [gRPC 的 HTTP 映射规则](https://github.com/grpc/grpc/blob/master/doc/http-grpc-status-mapping.md) 处理，HTTP 200 对应 UNKNOWN（2）。

#### 迁移 gRPC 状态告警

只有在 `roundtripstometrics` 的 `grpc.requireLabels` 中指定的标签才会输出。默认 `statusCodeMode: grpc` 让 `response.status_code` 使用 gRPC 状态，成功值为 `0`。旧版的成功 HTTP 响应通常为 `200`，它也可能携带 RPC 错误。依赖旧值的告警可先使用以下配置。

```yaml
processor:
  - name: roundtripstometrics
    config:
      grpc:
        statusCodeMode: http
        requireLabels: ["request.service", "response.status_code", "response.grpc_status_code", "response.http_status_code"]
```

同一次请求只计数一次。上述拒绝示例输出 `status_code="200",grpc_status_code="7",http_status_code="200"`。两个显式标签不受模式影响。切换模式不会改变 HTTP 指标、RoundTrip 或 Span。

滚动升级期间按实例区分新旧告警。新告警使用 `sum(rate(grpc_requests_total{grpc_status_code=~"[1-9]|1[0-6]"}[5m]))` 统计每秒失败的 RPC，正则会排除缺少该标签的旧实例。旧实例仍按 HTTP 规则监控传输错误。所有实例都上报显式标签，且验证成功和失败调用后，再切回 `grpc` 或移除 `response.status_code`。新增或移除标签会产生新的时间序列，需要为速率查询预留采样窗口。

#### 迁移告警和仪表盘

1. Prometheus 从 `/protocol/metrics` 抓取协议指标。将 [grpc-rules.yaml](../examples/observability/prometheus/grpc-rules.yaml) 加入 `rule_files`，按上面的配置提供 `service` 和显式状态码。在仓库根目录运行 `make test-rules`。
2. 导入 [Grafana 面板](../examples/observability/grafana/packetd-grpc.json)，选择 Prometheus 数据源和 job。总流量和覆盖率按 job 聚合，其他图按 job、service 聚合。老版本缺少显式状态时继续沿用原有的 HTTP 告警。
3. 查看显式状态覆盖率。新实例每秒 90 个成功、10 个拒绝，另有旧实例每秒 100 个调用时，覆盖率为 50%，有显式状态的非 OK 比例为 10%。全成功显示 0%，零流量没有比率。HTTP 错误和 RPC 错误可能来自同一请求，不能直接相加。
4. 示例在每秒至少 1 次请求时才告警。非 OK 比例高于 5% 持续 10 分钟，或显式状态覆盖率低于 99% 持续 30 分钟，分别产生告警。非 OK 包含调用方错误，请按服务目标调整阈值和状态集合。回滚前恢复原告警及 `http` 模式。

### HTTP

Metrics:
- http_requests_total
- http_request_duration_seconds
- http_request_body_bytes
- http_response_body_bytes

Labels: `method` `path` `status_code`

### HTTP2

Metrics:
- http2_requests_total
- http2_request_duration_seconds
- http2_request_body_bytes
- http2_response_body_bytes

Labels: `method` `path` `status_code`

### Kafka

Metrics:
- kafka_requests_total
- kafka_request_duration_seconds
- kafka_request_body_bytes
- kafka_response_body_bytes

Labels: `api` `version`

### MongoDB

Metrics:
- mongodb_requests_total
- mongodb_request_duration_seconds
- mongodb_request_body_bytes
- mongodb_response_body_bytes

Labels: `service` `source` `ok`

### MySQL

Metrics:
- mysql_requests_total
- mysql_request_duration_seconds
- mysql_request_body_bytes
- mysql_response_body_bytes
- mysql_response_affected_rows
- mysql_response_resultset_rows

Labels: `command`

### PostgreSQL

Metrics:
- postgresql_requests_total
- postgresql_request_duration_seconds
- postgresql_request_body_bytes
- postgresql_response_body_bytes
- postgresql_response_affected_rows

Labels: `command`
- command

### Redis

Metrics:
- redis_requests_total
- redis_request_duration_seconds
- redis_request_body_bytes
- redis_response_body_bytes

Labels: `command`

## Traces

Traces 遵守 OpenTelemetry 定义规范，其 SpanID/TraceID 为随机值。每种协议均给出了 Spec 参考链接。

### OTLP/HTTP 导出和回执

在 [参考配置](../cmd/static/packetd.reference.yaml) 中设置 `exporter.traces.endpoint`，使用 HTTP 或 HTTPS 的完整地址，如 `http://localhost:4318/v1/traces`。packetd 发送 Protobuf 数据，按 [OTLP/HTTP 规范](https://opentelemetry.io/docs/specs/otlp/#otlphttp-response) 处理接收端的回执。这里仅解析导出请求的回执，不读取被观测服务的业务正文。

- HTTP 200 和合法的 Protobuf 回执表示接收成功。空 Protobuf 消息也有效，响应正文解压后最多 4 MiB。请让网关保留回执，避免重定向或改写为 202、204 或 HTML 页面。
- 若回执包含 `partial_success.rejected_spans`，仅扣除明确拒收的条数。拒收数为零且带有错误消息时，记为全部接收并记录一次警告。两种情况都不会重发该批次。日志中不输出接收端的原始消息。
- `maxRetries` 默认 `0`，可设为 `1` 至 `5`。仅在未收到响应的连接故障或 HTTP 429、502、503、504 时额外尝试。等待时间从 100 ms 开始逐次翻倍并加随机抖动，同时遵守 `Retry-After` 的秒数或 HTTP 日期。所有尝试和等待共用单批 `timeout`，默认为 15 秒。
- 停机时所有在途请求和待发送批次共用一次 `timeout`，到期取消发送和等待。进程使用内存队列，超时或异常退出可能丢失数据，响应丢失时重试也可能产生重复。需要跨重启缓冲时，可让本机 [OpenTelemetry Collector 使用持久化发送队列](https://opentelemetry.io/docs/collector/resiliency/)。该队列只覆盖已交给 Collector 的数据。[本机 Compose 示例](../examples/otel-collector/README.md)可复现后端中断和重启。

### OTLP 队列与背压

`exporter.traces.sampleRate` 按可转换的请求独立随机采样，范围 0 至 1。默认 1 保留全部，0 跳过全部，0.1 长期平均保留约 10%。不按 Trace ID 关联采样，可能只看到一条调用链中的部分请求。仅影响 Span，文件、订阅和协议指标仍处理所有已配对记录。未启用 Trace 或协议没有转换器时不会计为采样跳过。

`exporter.traces.queueSize` 以 Span 为单位，可设为 0 至 1048576。默认 0 使用 `2 × runtime.NumCPU()`。容量只限制输入缓冲区，不含正在组装、排队导出和发送中的批次，也不限制单条 Span 的字节数。可从峰值每秒 Span 数乘以期望吸收的短暂阻塞秒数估算，再核对进程内存。

- 默认 `queueFullPolicy: block` 在输入队列满时等待。接收端长时间不可用会使处理请求的工作协程等待，可能引起抓包丢失。
- 可容忍 Trace 缺失的吞吐优先场景可设为 `drop_newest`。通过采样后先预留一个输入名额，满时跳过新记录的 Span 构造，保留原有积压。转换结束前该名额也计入容量。失败或取消会归还名额，接收端恢复后继续发送。队列丢弃、接收端拒绝和抓包丢失分别计数。

使用进程端点 `/metrics` 查看以下指标。三种 Span 结果从进程启动时就以零值提供。协议指标仍由 `/protocol/metrics` 提供。

| 指标 | 计数含义 |
| --- | --- |
| `packetd_trace_export_spans_total{result="accepted"}` | 接收端确认接收的 Span 数，含部分成功的已接收部分 |
| `packetd_trace_export_spans_total{result="rejected"}` | 合法回执明确拒收的 Span 数 |
| `packetd_trace_export_spans_total{result="unconfirmed"}` | 最终没有有效成功回执的 Span 数，包括请求失败、响应无效及停机未送出的记录 |
| `packetd_trace_export_retries_total` | 实际额外发送的请求次数，按批次计数 |
| `packetd_trace_export_warnings_total` | 零拒收且带警告的回执次数 |
| `packetd_trace_export_sampled_out_spans_total` | 按采样配置跳过的候选 Span 数 |
| `packetd_trace_export_build_errors_total` | 转换失败且未入队的记录数 |
| `packetd_trace_export_queue_size` | 在输入队列中等待的 Span 数，丢新模式包含正在转换的预留名额 |
| `packetd_trace_export_queue_capacity` | 已开启的输入缓冲区总容量 |
| `packetd_trace_export_dropped_spans_total{reason="queue_full"}` | 启用 drop_newest 后因队列满而未入队的 Span 数 |
| `packetd_trace_export_duration_seconds` | 每批发送耗时直方图，含重试和退避，不含排队时间 |

停止输入并完成排空后，受支持的候选数应等于采样跳过、转换失败、满队列丢弃、确认接收、明确拒收和未确认之和。发送 5 条，首次收到 503，重试后收到 `rejected_spans=1`，最终计入接收 4 条、拒收 1 条、重试 1 次。接收端的确认只覆盖当前一跳。进程退出前若有拒收或未确认的 Span，日志会记录汇总数。

### AMQP

> https://opentelemetry.io/docs/specs/semconv/messaging/rabbitmq/

Span Name: <class>.<method>

Span Attributes:
- messaging.name
- messaging.operation.name
- messaging.message.body.size
- messaging.amqp.destination.routing_key
- messaging.amqp.destination.exchange_name
- messaging.amqp.destination.queue_name
- server.address
- server.port
- network.peer.address
- network.peer.port

### DNS

> https://opentelemetry.io/docs/specs/semconv/dns/dns-metrics/

Span Name: <question.name>

Span Attributes:
- dns.request.size
- dns.response.size
- dns.question.type
- server.address
- server.port
- network.peer.address
- network.peer.port

### gRPC

> https://opentelemetry.io/docs/specs/semconv/rpc/grpc/

Span Name: <rpc.service>

Span Attributes:
- rpc.system
- rpc.method
- rpc.service
- rpc.grpc.status_code
- http.response.status_code
- rpc.request.size
- rpc.response.size
- server.address
- server.port
- network.peer.address
- network.peer.port
- rpc.grpc.request.metadata.<key>
- rpc.grpc.response.metadata.<key>

### HTTP/HTTP2

> https://opentelemetry.io/docs/specs/semconv/http/http-spans/

Span Name <http.request.method>

Span Attributes:
- http.request.size
- http.response.size
- http.request.method
- http.response.status_code
- url.full
- url.scheme
- server.address
- server.port
- client.remote.host
- network.peer.address
- network.peer.port
- network.transport
- network.protocol.name
- network.protocol.version
- http.request.header.<key>
- http.response.header.<key>

### Kafka

> https://opentelemetry.io/docs/specs/semconv/messaging/kafka/

Span Name <http.request.method>

Span Attributes:
- messaging.name
- messaging.operation.name
- messaging.operation.version
- messaging.client.id
- messaging.consumer.group.name
- messaging.message.body.size
- error.type
- server.address
- server.port
- network.peer.address
- network.peer.port

### MongoDB

> https://opentelemetry.io/docs/specs/semconv/database/mongodb/

Span Name <db.operation.name>

Span Attributes:
- db.system.name
- db.query.text
- db.operation.name
- db.request.size
- db.response.size
- db.namespace
- db.response.status_code
- db.response.ok
- error.type
- server.address
- server.port
- network.peer.address
- network.peer.port

### MySQL

> https://opentelemetry.io/docs/specs/semconv/database/mysql/

Span Name <db.operation.name>

Span Attributes:
- db.system.name
- db.query.text
- db.operation.name
- db.request.size
- db.response.size
- server.address
- server.port
- network.peer.address
- network.peer.port
- db.response.returned_rows
- error.type
- error.code
- error.sql_state
- db.response.affected_rows
- db.response.last_insert_id
- db.response.warnings
- db.response.info

### PostgreSQL

> https://opentelemetry.io/docs/specs/semconv/database/postgresql/

Span Name <db.operation.name>

Span Attributes:
- db.system.name
- db.operation.name
- db.request.size
- db.response.size
- server.address
- server.port
- network.peer.address
- network.peer.port
- db.query.text
- db.query.text
- db.response.returned_rows
- error.type
- error.code
- error.sql_state
- db.packet.flag

### Redis

>  https://opentelemetry.io/docs/specs/semconv/database/redis/

Span Name <db.operation.name>

Span Attributes:
- db.system.name
- db.operation.name
- db.request.size
- db.response.size
- server.address
- server.port
- network.peer.address
- network.peer.port
- response.data_type
