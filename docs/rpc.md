# Bolt 与 Triple 观测

[示例配置](rpc-agent.yaml) 将同一次完整调用送到 JSON、Prometheus 和 OTLP/HTTP。
示例绑定 127.0.0.1，使用 macOS 的 lo0。Linux 可改用 lo。业务流量需要位于明文链路上。
仅查看调用时可直接运行以下命令。

```sh
./packetd watch --ifaces lo0 --no-promisc --console --proto 'bolt;12200' --proto 'triple;50051'
```

字段来源与识别边界见 [Bolt](protocols/bolt.md) 和 [Triple](protocols/triple.md)。开发和测试步骤见[协议开发指南](protocols/README.md)。

## 协议指标

Prometheus 抓取 `/protocol/metrics`。表中前缀 P 可替换为 bolt 或 triple。
请求计数只包含已配对的调用。心跳、单向请求、缺失响应和未完成的流不进入耗时统计。

| 指标 | 类型 | 含义 |
| --- | --- | --- |
| P_requests_total | Counter | 已配对的调用数 |
| P_errors_total | Counter | 确认发生传输或 RPC 错误的调用数 |
| P_request_duration_seconds | Histogram | 请求开始到响应结束的观测时长 |
| P_request_body_bytes | Histogram | 请求载荷字节数 |
| P_response_body_bytes | Histogram | 响应载荷字节数 |

Bolt 的载荷为 Content，Triple 为各方向的 HTTP/2 DATA 载荷，含 gRPC 消息前缀，不含帧头和填充。
这两个协议都不记录正文、完整 Header 或 baggage。

- Bolt 的 status_code 为传输状态。0 记为 transport_ok，其他值为 transport_error。未反序列化时无法判断业务是否成功。
- Triple 的 status_code 为 HTTP 状态，grpc_status_code 为最终 RPC 状态。HTTP 非 200 记为 transport_error。HTTP 200 时，RPC 码 0 为 success，有效非零码为 rpc_error，缺失或非法码为 unknown。unknown 不累计到错误数。
- triple 规则允许同端口的普通 gRPC 兼容流量。按 protocol 标签区分 triple 与 grpc-compatible。

在 roundtripstometrics 的 bolt 或 triple 配置下通过 requireLabels 选择维度。
可选项为 request.service、request.method、request.service_version、request.protocol、response.status_code、
response.outcome，以及 Triple 的 response.grpc_status_code。支持公共的 client.address、client.port、
server.address、server.port。Bolt 的接口名与版本在指标和 Span 中拆分，原始 JSON 保留完整标识。
每个协议的转换器在其生命周期内最多保留 1024 个不同的标签组合，溢出时归入全 other 组合。
超过 256 字节或含非法 UTF-8、引号、反斜线和换行的值归为 other。
RequestID、StreamID、TraceID 和完整 URL 不能配置为指标标签。

按接口统计 Bolt 传输错误率，分母为零时不应解读为零错误率。

```promql
sum by (service, method) (rate(bolt_errors_total[5m]))
/
sum by (service, method) (rate(bolt_requests_total[5m]))
```

按接口统计明确识别为 Triple 的调用 P99 秒数。

```promql
histogram_quantile(0.99, sum by (le, service, method) (
  rate(triple_request_duration_seconds_bucket{protocol="triple"}[5m])
))
```

## 追踪

示例将 OTLP Protobuf POST 到 http://127.0.0.1:4318/v1/traces。
每条调用生成独立的 CLIENT Span，名称为 服务名/方法名。属性包含 RPC 协议、服务、方法、可用版本、
调用结果、两端地址和端口、双向载荷大小。Bolt 另记录协议版本、编码、超时和状态码。
Triple 分开记录 HTTP 和 gRPC 状态，并在可用时记录调用类型和分组。确认失败的 Span 标为 Error。

如需关联 SOFA 日志，在 controller.decoder.bolt 或 controller.decoder.triple 下显式设置
`captureSofaTraceID: true` 后重启。该选项默认关闭。开启后仅把不超过 128 字节的标识写入
`sofa.trace_id` 属性，保留独立的 OpenTelemetry TraceID，不推断父子关系。
请先确认 OTLP 接收端可以保存这些标识。

## 抓包诊断

在 `/metrics` 查看以下计数器，按配置协议标记，首次发生时才出现。

- `packetd_rpc_decode_errors_total` 记录明确拒绝的帧或头块，例如 Bolt CRC 失败、异常长度或损坏的 KV。
- `packetd_rpc_unmatched_total` 记录找不到可配对请求的响应，不表示请求超时次数。
- `packetd_rpc_stream_resets_total` 记录 gRPC 和 Triple 端口观察到的 RST_STREAM。

抓包从连接中途开始、数据丢失或请求已从匹配队列移除时，都可能出现未配对响应。
诊断计数不参与 RPC 错误率计算。
