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
| `make test-fuzz FUZZ_TIME=30s` | HTTP、HTTP/2、HTTP/2 分片、DNS，每个目标各执行指定时长 |
| `make test-stability STRESS_TIME=1m` | 反复创建、解码及释放，检查 GC 后堆、协程数及 Linux FD 数 |
| `make benchmark BENCH_COUNT=6` | 当前工作区的冷启动、连接复用、HPACK 和多流配对基准 |
| `make benchmark-compare BENCH_BASE=origin/master` | 同一份基准交替测量两个版本，生成 benchstat 报告并检查分配回退 |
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

[Linux 抓包测试](../sniffer/libpcap/pcap_linux_test.go) 单独验证 `lo` 和 `any`。在空过滤器、端口过滤器及两种重载方向下，每个回环数据报都应只收到一次。
[Integration 工作流](../.github/workflows/integration.yaml) 在仅启用回环设备的网络命名空间中执行这一组测试。
本机复现时可直接使用其中的 `unshare --net` 步骤，将 `RUNNER_TEMP` 指向临时目录。测试进程以普通用户运行，只给测试二进制授予 `CAP_NET_RAW`，并显式设置 `PACKETD_LOOPBACK_TEST=1`。

离线回放把 HTTP/2 和 gRPC 的请求、响应切成每段 5 字节。GET 和 204 直接在 HEADERS 结束。
gRPC 响应先发 DATA，再用 HEADERS 和 CONTINUATION 发送只有 grpc-status 的尾部字段。
回放和回环都检查流 ID、初始响应元数据及双向帧总字节数。
[分片模糊测试](../tests/quality/fragments_test.go) 还会独立改变 HPACK 头块和 TCP 的切点，
检查后续流能否读取首个流建立的动态表。

[流结束测试](../tests/quality/stream_end_test.go) 覆盖请求 DATA 发完前收到 HTTP 413 或 gRPC Trailers-Only 的情况。
请求和响应按流 ID 双向配对，允许从大流 ID 开始抓包。每个连接最多保留 100 个等待配对的流，达到上限后新流会淘汰最小的待配对流 ID。

HTTP/2 解码器按连接方向维护 HPACK 动态表。单个头部帧的载荷与拼接后的压缩头块分别限制为 64 KiB。
超限或头块中断时，解码器丢弃受影响的流并重置该方向的动态表。后续引用旧索引的头块可能暂时无法解码。
DATA 帧只计入传输大小，不保存业务正文。请求时间取初始帧首字节的到达时间，响应时间取结束帧最后一个字节的到达时间。

[DNS 测试](../protocol/pdns/datagram_length_test.go) 在回答、授权和附加区分别改变资源记录长度，再用同一解码器读取正常报文。
[控制器停机测试](../controller/shutdown_test.go) 在记录入队后立即停机，逐行检查 JSON 是否完整且唯一，并检查连接池和管理端口是否释放。
这两组测试都包含在 `go test -race ./...` 中。

## 协议性能对照

- [单向解码](../tests/quality/decoder_benchmark_test.go) 覆盖复用解码器的 HTTP、DNS、Redis、MySQL、PostgreSQL、MongoDB、Kafka 和 AMQP。原有的 HTTP、DNS 和 HTTP/2 冷启动基准仍包含创建和释放成本。
- [HTTP/2 解码](../tests/quality/http2_benchmark_test.go) 分别测量动态表索引、字面量、宽头部和跨段的 16 KiB DATA。
- [双向配对](../tests/quality/roundtrip_benchmark_test.go) 覆盖 HTTP/2、gRPC 的单次调用和 100 个在途请求逆序返回。每次检查两端流 ID、方法或服务名、状态、内容类型和帧总长度。逆序场景每个 op 为 100 笔，单笔耗时看 `ns/call`，分配量按 `calls/op` 换算。

[对照脚本](../tests/benchmark.sh) 在临时目录解包基线，分别预编译相同的测试文件，再交替执行两个二进制。
默认每个版本测量 10 轮，每项每轮 200 ms。通过 `BENCH_COUNT` 和 `BENCH_TIME` 调整。固定 GOMAXPROCS=1、GOGC=100，关闭 PGO。
本机没有 benchstat 时，脚本会安装固定版本到临时目录。原始样本、版本信息、分配检查结果和统计摘要写入 `dist/benchmark/`，可用 `BENCH_OUT` 指定其他目录。

PR 使用与目标分支的共同祖先。分支推送优先使用本次推送前的提交，若无有效祖先则回退到与 origin/master 的共同祖先。
基线等于 HEAD 时对比父提交。[分配检查](../tests/benchcheck/main.go) 要求两侧场景和样本数一致。
任一场景的 B/op 或 allocs/op 中位数增加超过 10% 会失败。耗时和吞吐量只供评审，不按共享机器的波动阻断合并。
这些基准覆盖协议解码和配对，不包含网卡抓包或外部导出。

## 新增协议或复现回归

1. 在 [traffic_test.go](../tests/integration/traffic_test.go) 的 examples 添加最小请求、响应、独立端口及协议名称。使用测试域名或文档地址，避免真实用户数据。
2. 在 [golden.json](../tests/integration/golden.json) 写入稳定字段。当前每个协议预期一条完整调用，额外的不完整消息应没有输出。切勿把绝对时间、临时端口或随机 ID 写入预期。
3. 运行回放和回环。集成工作流还会把 HTTP 预期从 200 改为 418，要求测试在指定字段失败。
4. 新增解码器时，在 [quality_test.go](../tests/quality/quality_test.go) 添加有效种子，在同目录的 `*_benchmark_test.go` 中添加基准。将 Fuzz 最小复现文件放入该包的 testdata/fuzz/目标名目录，并更新 Makefile 的目标列表。
5. 新协议的错误状态、边界和并发语义在协议包内补充单元测试。修改输出时同步 docs/roundtrips。

## 工作流与产物

`ci/**` 分支推送可以在 fork 中一次触发全部工作流。普通 PR 针对 master，发布演练可手动触发。
定时和手动入口需要默认分支已包含相应工作流。新分支验证使用 push。测试权限为只读，只有版本标签推送后的发布作业获得写权限。

- CI 上传覆盖率，增量 lint 以目标分支为基线。Integration 运行回放、反例和 Linux 网卡测试。
- Compatibility 运行原生回放和 Docker 启动检查。Robustness 在定时运行中延长 Fuzz 和资源检查时长，失败时保存 Fuzz 样本。
- Benchmark 在同一 Runner 上做协议性能对照。报告和原始样本通过 benchmark artifact 下载，检查失败时也保留已生成的文件。
- Security 用 actionlint 检查工作流，并列出 govulncheck 检出的可达公告。新增公告导致失败，已有公告仍保留在报告中。
- Release 在四个平台构建、解包、运行和验证校验和，下载 verified-release 后可用 `sha256sum -c SHA256SUMS` 核验。分支推送及手动运行均跳过发布。只有推送与 VERSION 一致的版本标签才创建 GitHub Release。
