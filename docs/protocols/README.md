# 协议开发指南

从 [Bolt](bolt.md) 学习独立的二进制帧解析与乱序匹配，从 [Triple](triple.md) 学习复用 HTTP/2 和 gRPC 协议栈。
两者都只提取元数据并统计载荷大小。示例使用合成数据，见 [Bolt JSON](../roundtrips/bolt.json)、
[Triple JSON](../roundtrips/triple.json) 和 [gRPC JSON](../roundtrips/grpc.json)。

## 1. 确定支持范围

先列出传输层、服务端口、请求方向、帧边界、配对键和结束条件。区分协议状态、业务结果和抓包缺失。
明确哪些字段需要保留、哪些只需计数。能复用已有协议栈时，优先复用其连接状态和分帧逻辑。
例如 Triple 通过 [NewHTTP2ConnPool](../../protocol/pgrpc/grpc.go) 传入转换函数，共用 HPACK、流匹配和最终状态判定。

## 2. 注册端口规则

1. 在 [socket](../../common/socket/socket.go) 定义 L7Proto 常量并更新 L7ProtoBased 的传输层映射。
2. 在 `protocol/p<协议名>` 中用 `init` 调用 `protocol.Register`，在 [controller/register.go](../../controller/register.go) 匿名导入新包。遗漏导入时，包内测试可能通过，但程序找不到连接池。
3. 如需配置，在 [DecoderConfig](../../controller/config.go) 增加字段与 `get` 分支，同步[配置模板](../../cmd/static/packetd.reference.yaml)。用无配置和显式配置分别测试默认行为。
4. 用 `watch --proto '协议名;端口'` 验证注册，再用 agent 的 `sniffer.protocols.rules` 配置。检查[端口映射](../../controller/portpools.go)，避免同一传输层端口重复配置。

## 3. 实现解码与配对

以 [Bolt 连接池](../../protocol/pbolt/bolt.go) 为例，`NewL7TCPConnPool` 依次接收匹配器、RoundTrip 和解码器的工厂函数。
[连接池](../../protocol/pool.go) 隔离各连接状态，双向解码器共享同一连接的匹配器。

- **解码**　实现 [Decoder](../../protocol/decoder.go) 的 `Decode` 和 `Free`。一次读取可能只有部分帧，也可能包含多帧。跨调用保存必要状态，复制需要长期保留的字节，避免引用已复用的读取缓冲。释放时清空残留状态。
- **异常**　在分配内存前检查长度和溢出，给重同步扫描设置上限。半帧应等待更多数据。解码返回错误时，调用方会丢弃本次返回的对象，注意测试“有效帧后紧跟坏帧”。
- **匹配**　将完整消息包装为 [role.Object](../../protocol/role/role.go)。仅当协议保证顺序时才按队列配对。并发协议需处理 ID 复用、乱序、复位、过期和容量淘汰。避免把未配对响应算作业务失败。
- **输出**　实现 [socket.RoundTrip](../../common/socket/packet.go) 的 `Proto`、`Request`、`Response`、`Duration`、`Validate`。在 Validate 中拒绝缺失必要字段或时间倒置的记录。用实际 JSON 序列化结果检查类型、单位和可选字段。

## 4. 接入指标与追踪

在 [指标处理器](../../processor/roundtripstometrics) 和 [追踪处理器](../../processor/roundtripstotraces) 检查配置、工厂注册与转换逻辑。
[共用调用模型](../../processor/internal/rpc/call.go) 当前只处理 Bolt 和 Triple，复用前先扩展类型分支。
限制标签基数，避免使用请求 ID、TraceID 或原始 URL。敏感字段默认关闭，分别检查 JSON、指标和 Span。
将[解码诊断](../../protocol/internal/rpcstats/stats.go)与服务错误分开统计。参见[观测配置](../rpc.md)。

## 5. 验证与提交

在仓库根目录运行。竞态检查需要支持 race 的 Go 工具链和 CGO。回环测试需要 Python 3 和抓包权限，Linux 将 lo0 改为 lo。

```sh
go test ./...
go test -race ./protocol/pbolt ./protocol/ptriple ./protocol/pgrpc ./protocol/phttp2 ./processor/roundtripstometrics ./processor/roundtripstotraces
go test ./protocol/pbolt -run '^$' -fuzz '^FuzzDecode$' -fuzztime=8s
make build
python3 protocol/pbolt/testdata/loopback.py ./packetd lo0
```

| 测试层次 | 应检查的行为 |
| --- | --- |
| 字节流 | 逐个拆分点、连续多帧、截断、错误长度、坏校验和后续恢复 |
| 连接 | 并发连接使用相同 ID、乱序、重复、过期、流复位 |
| 协议 | Bolt 心跳与单向请求、Triple 元数据冲突、仅尾部头块、普通 gRPC 兼容、非法状态 |
| 导出 | 样例字段和时间、指标增量与标签、Span 状态、敏感信息默认关闭 |
| 真实 SDK | 先启动抓包，再新建连接，按方法对齐客户端记录、JSON、指标和 Span |

回环脚本只覆盖 Bolt。真实 SDK 需另备客户端和服务端，按[快速上手](../quickstart.md#本机验证-rpc)配置，
参考[验证记录](../performance.md#rpc-端到端验证)核对结果。新增协议时同步 README、协议页、JSON 示例、配置模板和[观测文档](../observability.md)。
