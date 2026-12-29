# 本机与 GitHub Actions 验证

从仓库根目录运行。使用 Go 1.24、CGO、C 编译器、Python 3 和 libpcap 开发头文件。
Ubuntu 安装 `libpcap-dev`，macOS 使用 Command Line Tools 的 SDK。
测试中的 PCAP、HTTP 和 RPC 内容均为合成数据，不需要生产抓包文件或远程 Collector。

| 命令 | 检查内容 |
| --- | --- |
| `make verify` | 单元测试、文档、示例配置、离线回放、依赖完整性和空白错误 |
| `make test-race` | 全部 Go 包的竞态测试。外部抓包进程另行运行 |
| `make test-replay` | 构建 CLI、生成临时 Ethernet PCAP、执行 watch、对照 JSON |
| `make test-e2e` 或 `make test-observability` | 启动 agent、回环收发、核对 JSON、指标和 Protobuf Span |
| `make test-fuzz FUZZ_TIME=30s` | HTTP、HTTP/2、DNS，每个目标各执行指定时长 |
| `make test-stability STRESS_TIME=1m` | 反复创建、解码及释放，检查 GC 后堆、协程数及 Linux FD 数 |
| `make benchmark BENCH_COUNT=6` | 三种协议的单次解码、吞吐量及分配基准 |
| `make verify-docs` | 加载参考 YAML、校验 RoundTrip 示例结构和 Markdown 相对链接 |

## 集成测试

离线回放无需抓包权限。真实回环测试使用动态端口和 macOS 的 lo0 或 Linux 的 lo。
Linux 可在隔离的测试机上仅授权刚构建的二进制。重新执行 make build 后需要重新授权。

```sh
make build
sudo setcap cap_net_raw=ep ./packetd
PACKETD_BIN="$PWD/packetd" PACKETD_LIVE=1 go test -v -count=1 -run TestLive ./tests/integration
sudo setcap -r ./packetd
```

在有 BPF 读取权限的 macOS 上直接执行 `make test-e2e`。
服务端、客户端和 OTLP 接收端都在本机。测试使用 HTTP、HTTP/2、gRPC、Redis 和 DNS 的线格式样本，
不依赖真实 SDK。按协议和服务端口核对 JSON、请求数、耗时与双向字节数直方图、Span 耗时和大小，额外验证 HTTP 的状态和 traceparent 关联。
只运行 `go test ./...` 时，未设置环境变量的外部进程测试会跳过。

## 新增协议或复现回归

1. 在 [traffic_test.go](../tests/integration/traffic_test.go) 的 examples 添加最小请求、响应、独立端口及协议名称。使用测试域名或文档地址，避免真实用户数据。
2. 在 [golden.json](../tests/integration/golden.json) 写入稳定字段。当前每个协议预期一条完整调用，额外的不完整消息应没有输出。切勿把绝对时间、临时端口或随机 ID 写入预期。
3. 运行回放和回环。集成工作流还会把 HTTP 预期从 200 改为 418，要求测试在指定字段失败。
4. 新增解码器时，在 [quality_test.go](../tests/quality/quality_test.go) 添加有效种子和基准。将 Fuzz 最小复现文件放入该包的 testdata/fuzz/目标名目录，并更新 Makefile 的目标列表。
5. 新协议的错误状态、边界和并发语义在协议包内补充单元测试。修改输出时同步 docs/roundtrips。

## 工作流与产物

`ci/**` 分支推送可以在 fork 中一次触发全部工作流。普通 PR 针对 master，发布演练可手动触发。
定时和手动入口需要默认分支已包含相应工作流。新分支验证使用 push。测试权限为只读，只有版本标签推送后的发布作业获得写权限。

- CI 上传覆盖率，增量 lint 以目标分支为基线。Integration 运行回放、反例和 Linux 网卡测试。
- Compatibility 运行原生回放和 Docker 启动检查。Robustness 在定时运行中延长 Fuzz 和资源检查时长，失败时保存 Fuzz 样本。
- Benchmark 在同一 Runner 使用同一套基准分别测量基线与当前版本。原始样本通过 artifact 下载，benchstat 摘要供评审，不因共享机器耗时波动直接阻断。
- Security 用 actionlint 检查工作流，并列出 govulncheck 检出的可达公告。新增公告导致失败，已有公告仍保留在报告中。
- Release 在四个平台构建、解包、运行和验证校验和，下载 verified-release 后可用 `sha256sum -c SHA256SUMS` 核验。分支推送及手动运行均跳过发布。只有推送与 VERSION 一致的版本标签才创建 GitHub Release。
