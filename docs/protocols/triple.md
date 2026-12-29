# Triple 与 gRPC 兼容流量

使用 `triple` 观察明文 HTTP/2。一个端口只配一条规则，避免与 `grpc`、`http2` 重叠。
需要原有 gRPC JSON 格式时继续使用 `grpc`。TLS 密文、HTTP/1 和 gRPC-Web 不在此解析器的支持范围内。

```sh
./packetd watch --ifaces lo0 --no-promisc --console --proto 'triple;50051'
```

## 如何识别

[请求解析器](../../protocol/ptriple/triple.go) 只接受 POST。解析 MIME 参数后，媒体类型必须为
`application/grpc` 或以 `application/grpc+` 开头。无法确定服务或方法时不输出。

顶层 `Proto=triple` 表示命中的规则。下面任一 Triple 专属头非空时，`Request.Protocol=triple`。
只有 SOFA 头、链路 ID 或普通 gRPC 特征时为 `grpc-compatible`。统计明确识别的 Triple 调用时应筛选 `protocol="triple"`。

| JSON 字段 | Triple 专属头（按优先级） | 回退来源 |
| --- | --- | --- |
| Service | `tri-service-name` | SOFA 目标接口 → 路径中的服务 |
| ServiceVersion | `tri-service-version` | SOFA 目标版本 |
| Method | — | `sofa_head_method_name` → 路径末段 |
| Group | `tri-service-group` | — |
| InvokeType | `tri-trace-invoke-type` | — |
| ProtocolType | `tri-trace-protocol-type` → `tri-type` | — |

`Target` 来自 `:authority`。`SofaTarget` 保留 `sofa_head_target_service`，按首个冒号拆分接口和版本。
`Path` 去掉查询串，按最后一个斜杠拆分 `/服务/方法`。
两侧都有值时，若所选服务或方法与路径不符、Triple 服务与 SOFA 接口不符、或所选版本与 SOFA 版本不符，
输出 `MetadataConflict=true`，仍按表中顺序取值。

开启 [SOFA 关联](../rpc.md#追踪) 后，依次取 `rpc_trace_context.sofatraceid`、`tri-trace-traceid`、
`sofa-traceid` 中首个非空值。超过 128 字节则忽略。该 ID 只用于 Span 属性。

## 从帧到调用

1. [HTTP/2 解码器](../../protocol/phttp2/decoder.go) 从 TCP 字节流读取 9 字节帧头（长度 3、类型 1、标志 1、保留位和流 ID 共 4 字节）。各方向独立维护 HPACK 状态。应在建连前启动抓包，中途接入可能缺少动态表。
2. HEADERS 可延续到 CONTINUATION。`END_HEADERS` 表示头块完整，`END_STREAM` 表示本方向结束。响应可以只有一组携带最终状态的头（Trailers-Only）。
3. `Size` 按方向累计 DATA 有效载荷，包括 gRPC 消息前缀，排除帧头和填充。流式调用按流统计，不拆分消息，不反序列化正文。
4. [共享的 RPC 匹配器](../../protocol/pgrpc/grpc.go) 在连接内按 StreamID 配对，允许多流交错。并发流跟踪上限为 100。复位或未配对的流不生成完整调用。

## 状态判定

[Triple 示例](../roundtrips/triple.json) 的 HTTP 请求成功，但 RPC 返回 5，因此计入错误。
[gRPC 示例](../roundtrips/grpc.json) 使用相同判定逻辑，其 HTTP 字段沿用 `Response.Status`。

| HTTPStatus | 最终 grpc-status | Outcome |
| --- | --- | --- |
| 非空且非 200 | 任意 | `transport_error` |
| 200 | 0 | `success` |
| 200 | 1 到 16 | `rpc_error` |
| 缺失，或 200 且 RPC 码缺失或非法 | — | `unknown` |

`GRPCStatus` 保存规范的十进制字符串，非法或缺失时为 `unknown`。只有两种明确错误计入
`triple_errors_total`。详见[指标与追踪](../rpc.md)和[开发指南](README.md)。
