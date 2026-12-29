# Bolt V1 / V2 与 SOFA RPC

在服务端口配置 `bolt`，同一条规则可识别两个版本。只支持明文 TCP。先开始抓包，再建立连接。

```sh
./packetd watch --ifaces lo0 --no-promisc --console --proto 'bolt;12200'
```

[JSON 示例](../roundtrips/bolt.json) 中，请求与响应的 `RequestID` 均为 42。
`Timeout` 是客户端声明的毫秒数，`Duration` 是从请求首字节到响应帧收齐的观测时长。
`Status=0` 只表示传输成功。非零状态计入传输错误。`BusinessStatus` 始终为 `unknown`。
`Codec` 保留线上的数值，packetd 不加载序列化器，也不读取业务参数或返回值。

## 帧布局

[解码器](../../protocol/pbolt/decoder.go) 按大端序读取。下表为从 0 开始的字节偏移，范围含两端。

| 字段 | V1 | V2 | 说明 |
| --- | --- | --- | --- |
| Protocol | 0 | 0 | `0x01` 或 `0x02`，对应 JSON 的 Version |
| 协议版本字节 | — | 1 | V2 附加字段 |
| Type | 1 | 2 | 0 响应、1 请求、2 单向请求 |
| CmdCode | 2–3 | 3–4 | 0 心跳、1 RPC 请求、2 RPC 响应 |
| 命令版本 | 4 | 5 | 1 字节 |
| RequestID | 5–8 | 6–9 | 连接内匹配 |
| Codec | 9 | 10 | 序列化标识 |
| Switch | — | 11 | 最低位为 1 时帧尾带 CRC |
| Timeout（仅请求） | 10–13 | 12–15 | 毫秒 |
| Status（仅响应） | 10–11 | 12–13 | 传输状态 |

固定头长度 L 在 V1 请求、响应中分别为 22、20 字节，在 V2 中分别为 24、22 字节。
从 L−8 开始依次为 ClassLen（2）、HeaderLen（2）、ContentLen（4）。
固定头后依次为 Class、Header、Content 和可选的 4 字节 CRC32 IEEE。校验范围从帧首到 Content 末尾。
`Size` 只计 ContentLen，跳过正文时仍会按需更新 CRC。

## SOFA 请求头

[SimpleMap](../../protocol/pbolt/header.go) 重复编码键长、键、值长、值，长度为 4 字节有符号整数，值长 −1 表示空值。
长度越界会丢弃该消息。键忽略大小写，同一键取首个符合限制的非空值，跳过超过 1024 字节的值。

| 输出 | 取值顺序 |
| --- | --- |
| Service | `service` → `sofa_head_target_service` → `unknown`，保留接口版本后缀 |
| Method | `sofa_head_method_name` → `unknown` |
| Span 的 sofa.trace_id | 显式开启后才读取 `rpc_trace_context.sofatraceid`，最多 128 字节 |

## 分帧与匹配

- 每个方向独立处理 TCP 分片和粘包。单帧上限 64 MiB，连续失步扫描上限 64 KiB，超过扫描预算后停止解析该方向。CRC 错误的帧不参与配对。
- [匹配器](../../protocol/pbolt/matcher.go) 按连接和 RequestID 查找，并核对版本，允许响应乱序。重复的在途 ID 会被隔离，避免错误关联。
- 每条连接最多保留 4096 项，满时淘汰最早项。处理下一条消息时清理已满 60 秒的项。缺失响应不会生成超时结果。心跳和单向调用不生成 RoundTrip。

遇到计数偏少时，先查[抓包诊断](../rpc.md#抓包诊断)，再用[开发指南](README.md)中的回环脚本验证分片、匹配与校验。
