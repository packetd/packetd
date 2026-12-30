# 本机与 GitHub Actions 验证

从仓库根目录运行。需要 Go 1.26.12 或更新版本、CGO、C 编译器、Python 3、jq 和 libpcap 开发头文件。
原生 CI 和镜像构建都核对[编译器版本](../.github/go-version)。本机可用 `export GOTOOLCHAIN=go1.27.5` 复现。
Linux 兼容性任务还会使用 [go.mod](../go.mod) 声明的最低版本执行 `go test -mod=readonly ./...`。
Ubuntu 安装 `libpcap-dev`，macOS 使用 Command Line Tools 的 SDK。
测试中的 PCAP、HTTP 和 RPC 内容均为合成数据，不需要生产抓包文件或远程 Collector。

| 命令 | 检查内容 |
| --- | --- |
| `make verify` | 单元测试、文档、示例配置、离线回放、停机行为、依赖完整性和空白错误 |
| `make test-ci` | 用临时 Git 仓库检查事件基线，模拟同一提交出现新公告 |
| `make image IMAGE=packetd:local` | 在本机构建镜像，写入当前 Git SHA 并核对 Go 版本 |
| `make test-race` | 全部 Go 包的竞态测试。外部抓包进程另行运行 |
| `make test-replay` | 构建 CLI、生成临时 Ethernet PCAP、执行 watch、对照 JSON |
| `make test-shutdown` | 用真实进程、管道和信号检查正常排空、强制退出、诊断和退出码 |
| `make test-e2e` 或 `make test-observability` | 启动 agent、回环收发、核对 JSON、指标和 Protobuf Span |
| `make test-rules` | 用 promtool 校验 gRPC 记录规则、迁移场景和告警，并检查 Grafana 面板引用 |
| `make test-collector` | 需要 Docker Compose 与回环抓包权限，验证持久化、过载、强制退出与存储错误 |
| `make benchmark-observability` | 统计 gRPC 标签转换、聚合、抓取和 Trace 入队到批量消费的开销 |
| `make test-pressure PRESSURE_ROUNDS=10` | 回环验证 HTTP、Redis 和 DNS 的 Trace 采样与过载，交替测试本地输出和 OTLP 同时停读及恢复 |
| `make benchmark-output` | 比较各个输出组合、Span 构造、复制和 100 条一批的 OTLP 编码 |
| `make test-fuzz FUZZ_TIME=30s` | HTTP、HTTP/2、HTTP/2 分片、DNS，每个目标各执行指定时长 |
| `make test-stability STRESS_TIME=1m` | 反复创建、解码及释放，检查 GC 后堆、协程数及 Linux FD 数 |
| `make benchmark BENCH_COUNT=6` | 当前工作区的冷启动、连接复用、HPACK 和多流配对基准 |
| `make benchmark-compare BENCH_BASE=origin/master` | 同一份基准交替测量两个版本，检查分配和重复出现的耗时回退 |
| `make verify-docs` | 加载参考 YAML、校验 RoundTrip 示例结构和 Markdown 相对链接 |

## 集成测试

`make test-shutdown` 无需抓包权限。测试用合成 DNS 报文填满标准输出管道，检查同步写入和异步队列阻塞时的待处理数量。恢复读取后逐条核对 2,048 个请求 ID，检查缺失和重复。其他场景包括无读端的命名管道、标准错误堵塞或关闭、SIGHUP 重载卡住、OTLP 不应答、重复终止信号和非法参数。测试自身的超时杀进程会使测试失败。`Integration` 将普通构建的日志保存为 `shutdown`，另用启用竞态检测的二进制重跑。使用说明见[停机时限与强制退出](./observability.md#停机时限与强制退出)。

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
默认和迁移两种场景各启动一次 agent，每个协议在每个场景只产生一次调用，指标必须具有完全匹配的标签和唯一的序列。进程退出后再次核对记录总数。
迁移场景同时核对 gRPC 兼容标签和两个显式状态标签，并让本机 OTLP 接收端先返回 503、重试后拒收一条。测试从 `/metrics` 检查最终接收数、拒收数和重试次数。详见[导出和回执](./observability.md#otlphttp-导出和回执)。
只运行 `go test ./...` 时，未设置环境变量的外部进程测试会跳过。

[Linux 抓包测试](../sniffer/libpcap/pcap_linux_test.go) 单独验证 `lo` 和 `any`。在空过滤器、端口过滤器及两种重载方向下，每个回环数据报都应只收到一次。
[Integration 工作流](../.github/workflows/integration.yaml) 在仅启用回环设备的网络命名空间中执行这一组测试。
本机复现时可直接使用其中的 `unshare --net` 步骤，将 `RUNNER_TEMP` 指向临时目录。测试进程以普通用户运行，只给测试二进制授予 `CAP_NET_RAW`，并显式设置 `PACKETD_LOOPBACK_TEST=1`。

离线回放把 HTTP、Redis、HTTP/2 和 gRPC 两个方向的 TCP 数据切成每段 5 字节。DNS 保留 UDP 数据报边界。
等文件读完、进程排空并退出后，逐条核对数量、采集时间戳和耗时。相同时间戳表示零耗时，时间倒序的记录无效。
HTTP/2 的 GET 和 204 直接在 HEADERS 结束。gRPC 在 HTTP 200 和 DATA 之后用 HEADERS 和 CONTINUATION 发送 `grpc-status=7` 和消息。
回放和回环都检查流 ID、初始元数据、RPC 状态和双向帧总字节数。回环还要求指标和 Span 反映 RPC 错误。
[分片模糊测试](../tests/quality/fragments_test.go) 还会独立改变 HPACK 头块和 TCP 的切点，
检查后续流能否读取首个流建立的动态表。

[流结束测试](../tests/quality/stream_end_test.go) 覆盖请求 DATA 发完前收到 HTTP 413 或 gRPC Trailers-Only 的情况。
请求和响应按流 ID 双向配对，允许从大流 ID 开始抓包。每个连接最多保留 100 个等待配对的流，达到上限后淘汰最早进入等待的流。
[重置测试](../protocol/phttp2/reset_test.go) 检查双向取消、提前返回、同一分段内的响应和重置、跨方向重置时的 HPACK 索引，以及后续长请求能否正常匹配。

HTTP/2 解码器按连接方向维护 HPACK 动态表。单个头部帧的载荷与拼接后的压缩头块分别限制为 64 KiB。
超限或头块中断时，解码器丢弃受影响的流并重置该方向的动态表。后续引用旧索引的头块可能暂时无法解码。
DATA 帧只计入传输大小，不保存业务正文。请求时间取初始帧首字节的到达时间，响应时间取结束帧最后一个字节的到达时间。

HTTP/1.1 与 Redis 对同一连接采用有序配对，最多保留 1024 个请求。超出容量后，丢弃最早的请求，并跳过对应的响应，避免后续请求错配。
[DNS 测试](../protocol/pdns/datagram_length_test.go) 在回答、授权和附加区分别改变资源记录长度，再用同一解码器读取正常报文。
DNS 每个连接保留至多 64 个候选查询，在一分钟的采集时间内按 ID、操作码、问题名、类型和类匹配。无问题段的响应只接受唯一候选。
[控制器停机测试](../controller/shutdown_test.go) 在记录入队后立即停机，逐行检查 JSON 是否完整且唯一，并检查连接池和管理端口是否释放。
[追踪停机测试](../controller/trace_shutdown_test.go) 验证健康接收端能收到最后一批。停机时未完成和排队中的 OTLP 请求共用一个导出超时预算，超时后记录未确认的 Span 数，不能保证远端全部接收。使用 `go test -race ./exporter/... ./controller` 复查回执、重试、超时和停机计数。
[路由测试](../controller/portpools_routing_test.go) 覆盖 TCP 与 UDP 同端口、不同主机和无效重载。主机名在加载时解析，重载失败保留原路由。
以上测试都包含在 `go test -race ./...` 中。

## 协议性能对照

- [单向解码](../tests/quality/decoder_benchmark_test.go) 覆盖复用解码器的 HTTP、DNS、Redis、MySQL、PostgreSQL、MongoDB、Kafka 和 AMQP。原有的 HTTP、DNS 和 HTTP/2 冷启动基准仍包含创建和释放成本。
- [HTTP/2 解码](../tests/quality/http2_benchmark_test.go) 分别测量动态表索引、字面量、宽头部和跨段的 16 KiB DATA。
- [双向配对](../tests/quality/roundtrip_benchmark_test.go) 覆盖 HTTP/2、gRPC 的单次调用和 100 个在途请求逆序返回。每次检查两端流 ID、方法或服务名、状态、内容类型和帧总长度。逆序场景每个 op 为 100 笔，单笔耗时看 `ns/call`，分配量按 `calls/op` 换算。
- [流表压力](../tests/quality/pressure_benchmark_test.go) 先预热至容量上限，再测量单向请求、未完成请求、服务端和客户端取消、提前响应后重置。

[对照脚本](../tests/benchmark.sh) 在临时目录解包基线，分别预编译相同的测试文件，再交替执行两个二进制。
默认每个版本测量 10 轮，每项每轮 200 ms。通过 `BENCH_COUNT` 和 `BENCH_TIME` 调整。固定 GOMAXPROCS=1、GOGC=100，关闭 PGO。
本机没有 benchstat 时，脚本会安装固定版本到临时目录。原始样本、版本信息、分配检查结果和统计摘要写入 `dist/benchmark/`，可用 `BENCH_OUT` 指定其他目录。

[基线选择](../tests/ci-base.sh) 对 PR 使用合并检出中的目标分支 SHA。master 推送必须提供有效且不同的前序祖先，否则明确失败。
其他分支的基准优先使用推送前的祖先提交。首次推送、手动运行和本机默认使用与 origin/master 的共同祖先，若与 HEAD 相同则使用父提交。无法得到独立基线时终止检查。
[回退检查](../tests/benchcheck/main.go) 要求两侧场景和样本数一致。任一场景的 B/op 或 allocs/op 中位数增加超过 10% 会失败。
至少测量 5 轮时，如果 ns/op 中位数增加超过 30%，且至少 80% 的配对轮次都超过这一幅度，检查也会失败。较小差异和吞吐量看 benchstat 报告。
这些基准覆盖协议解码和配对，不包含网卡抓包或外部导出。

### 可观测性基准

### 抓包和导出隔离

`make test-pressure PRESSURE_ROUNDS=10` 需要回环抓包权限。`TestTracePressure` 分别检查关闭 Trace、采样率为零、正常发送、默认队列阻塞、小队列阻塞和过载丢弃。每种模式各发送 HTTP、Redis、DNS 32 笔，校验本地记录和 Span 去向。

`TestOutputPressure` 每轮交替调整场景顺序，比较两个出口关闭、两个出口正常、仅 JSON 停读、JSON 和 OTLP 同时停读。使用同一 UDP 连接发送 2048 笔不同 ID 的 DNS 请求。标准输出接入可暂停读取的系统管道，测试接收端可独立暂停 OTLP 回执。先确认所有请求均计入协议指标，再恢复输出。额外发送 1 笔恢复探测，核对 JSON 行数、唯一 ID、OTLP 实收数、各出口丢弃数、队列排空和内核丢包。健康场景等待可用空间，停读出口显式选择 `drop_newest`。

- `calls_per_second` 从首笔请求开始发送计到协议指标可见，包含发生器、回环、抓包和指标抓取开销。`sender_p99_us` 为发送端请求和应答的往返 P99。
- `visible_p99_ms` 按每 16 笔为一组，测量从开始发送这组请求到看到累计协议计数到达对应阈值的时间。每 2 ms 轮询，包含内核抓包缓冲和 HTTP 读取，多个消费者可能乱序完成。该值不表示单条解码延迟。
- 输出计数含恢复探测，耗时不含恢复探测。丢弃保护的是未阻塞的出口，需和实际交付量一起看。`Robustness` 将 10 轮原始值和中位数汇总存入 `export-pressure`。仅对计数、隔离、恢复及覆盖范围做强制检查，耗时先观察。`Integration` 另建带竞态检测的进程重跑回放和停读测试，竞态检测期间的时间不做性能比较。

`make benchmark-output` 使用解码完成的 HTTP 请求响应，分别测量关闭输出、慢订阅、文件、两者同时开启、异步文件、异步文件加订阅、Trace 关闭与队列满的成本。文件基准包含结束排空。另测 Span 转换、复制、转移所有权和每批 100 条的 protobuf 编码。下载 `observability-benchmark` 中的 `output.txt` 和 `output-summary.txt` 查看结果。

`Benchmark` 单独运行 [gRPC 指标](../processor/roundtripstometrics/grpc_benchmark_test.go)和 [Trace 导出](../exporter/trace_benchmark_test.go)基准，下载 `observability-benchmark` 查看原始数据。后者使用内存接收端，真实网络影响看 `Robustness` 的 `TestTracePressure` 日志。比较正常、阻塞和丢弃模式时同时核对接收量、Span 丢弃和内核丢包，不能把主动丢弃带来的时间差计作解析加速。

gRPC 样本有 64 个服务，每个服务分别收到 HTTP/RPC 状态 200/0、200/7、503/14。每组观测一个计数器和三个直方图，按实际组合检查序列数量、重复调用不增加序列、计数不丢失及 Remote Write 序列数量。堆内存差值受进程噪声影响，只作参考。新基准先报告时间和分配，原有协议性能门槛保持不变。

`Integration` 通过 [Compose 示例](../examples/otel-collector/README.md) 在隔离的随机回环端口上验证 Collector。`collector-recovery` 中记录入队、恢复和重复数量，失败时输出容器日志。CI 使用 promtool 3.17.0 运行 [规则样本](../examples/observability/prometheus/grpc-rules-test.yaml)。

## 新增协议或复现回归

1. 在 [traffic_test.go](../tests/integration/traffic_test.go) 的 examples 添加最小请求、响应、独立端口及协议名称。使用测试域名或文档地址，避免真实用户数据。
2. 在 [golden.json](../tests/integration/golden.json) 写入稳定字段。当前每个协议预期一条完整调用，额外的不完整消息应没有输出。切勿把绝对时间、临时端口或随机 ID 写入预期。
3. 运行回放和回环。集成工作流还会把 HTTP 预期从 200 改为 418，要求测试在指定字段失败。
4. 新增解码器时，在 [quality_test.go](../tests/quality/quality_test.go) 添加有效种子，在同目录的 `*_benchmark_test.go` 中添加基准。将 Fuzz 最小复现文件放入该包的 testdata/fuzz/目标名目录，并更新 Makefile 的目标列表。
5. 新协议的错误状态、边界和并发语义在协议包内补充单元测试。修改输出时同步 docs/roundtrips。

## 工作流与产物

`ci/**` 分支推送可以在 fork 中一次触发全部工作流。普通 PR 针对 master，发布演练可手动触发。
定时和手动入口需要默认分支已包含相应工作流。新分支验证使用 push。构建和测试使用只读权限。仅独立的 CodeQL 上传任务申请安全报告写权限，只有版本标签推送后的发布任务申请仓库内容写权限。

- CI 上传覆盖率，增量 lint 和安全检查在普通分支推送时对比与 origin/master 的共同祖先，PR 与 master 推送使用上述事件基线。Integration 运行回放、停机、反例和 Linux 网卡测试。
- Compatibility 在 Linux 和 macOS 运行原生回放及停机测试，并在 Linux 上检查 Docker 启动、组件和漏洞。Robustness 在定时运行中延长 Fuzz 和资源检查时长，失败时保存 Fuzz 样本。
- Benchmark 在同一 Runner 上做协议性能对照。报告和原始样本通过 benchmark artifact 下载，检查失败时也保留已生成的文件。
- Security 用 actionlint 检查工作流，并用 govulncheck 检查源码和本次构建的 packetd 二进制。源码可达或二进制符号命中任一公告都导致失败。
- Release 在四个平台构建、解包、运行和验证校验和，下载 verified-release 后可用 `sha256sum -c SHA256SUMS` 核验。分支推送及手动运行均跳过发布。只有推送与 VERSION 一致的版本标签才创建 GitHub Release。

### 核对 fork 与上游 PR 的结果

比较两份 `benchmark` 报告前，先核对各自 `metadata.txt` 中的 `baseline` 和 `candidate`。fork 连续推送时通常只比较本次增量。上游 PR 对比目标分支提交和 GitHub 的[测试合并提交](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#how-the-merge-branch-affects-your-workflow)，因此 `candidate` 可能与源分支提交不同。即使两次测试的代码相同，基线不同也会改变报告中的百分比。

如果 [Compatibility](../.github/workflows/compatibility.yaml) 的原生任务被取消，先看该任务的注释和步骤。注释显示未分配到托管运行器且没有执行任何步骤时，回放和停机测试都还没开始。可在对应系统运行 `make test-replay test-shutdown`，再由有上游写权限的维护者[单独重跑该任务](https://docs.github.com/en/actions/how-tos/manage-workflow-runs/re-run-workflows-and-jobs)。如果步骤已经执行，按首个失败步骤的日志排查。

### 定时扫描与镜像复现

所有事件都要求 `head.ids` 和 `binary.ids` 为空。定时和 master 手动扫描以零为基线，其他事件另外对照基线提交，生成 `new.ids` 辅助排查。即使两个版本同时受新公告影响，检查也会失败。扫描器退出异常、空报告、无效 JSON 或缺少模块清单同样会失败。

在 [Security 工作流](../.github/workflows/security.yaml) 指定的版本上安装 `govulncheck`，运行 `bash tests/advisories.sh`。如使用 GVM 等版本管理器，请确保 `GOROOT` 和 `PATH` 指向当前工具链。查看 `vulnerability-report` 中的 `metadata.txt` 核对版本与数据库时间，使用 `head.json` 复核调用路径，使用 `binary.json` 复核二进制符号。二进制扫描可能保守地报告未调用的函数，模块或包级别的匹配仅留在 JSON 中供复核。

运行 `make image IMAGE=packetd:local`，再用 `docker run --rm packetd:local version` 检查 GitHash。
直接使用 Docker 时需传入 `--build-arg COMMIT="$(git rev-parse HEAD)"`。更新 Go 时同步修改版本文件和 Dockerfile 的官方镜像版本与多架构摘要，运行原生及容器检查。

### 数据库、镜像与发布包检查

Security 的每次 `audit` 运行都会下载一份 [Go 漏洞库快照](https://go.dev/doc/security/vuln/database)，同一个任务内的扫描共用这份快照。对比官方索引、压缩包和扫描报告中的修改时间，记录 SHA256。修改时间是公告版本信息，不能用距当前日期的天数推断下载失败。

Compatibility 在 Docker 启动检查后按镜像 ID 运行 Trivy，另有每日镜像检查。本机可使用 Trivy 0.77.0 执行 `bash tests/scan-image.sh packetd:local`。查看 `image-audit` 中的完整 JSON 和 `policy.json`。缺少 Debian、libpcap 或 Go 清单，以及有可用修复版本的 HIGH、CRITICAL 记录均使检查失败。无可用修复的记录单列，维护者应根据上游状态复核影响并在有修复时更新。组件匹配和 Go 可达符号命中含义不同。

Release 对四个归档独立核验文件名、SHA256、成员类型、平台、CGO、编译器、提交和版本，随后对解包文件运行二进制扫描。本机安装和工作流一致的 Trivy 与 govulncheck。将四个平台的 archive 产物解压到同一目录，在对应提交运行 `bash tests/verify-release.sh dist`。检查报告见 `release-audit`。版本标签还会在发布前独立检查镜像，镜像只在当前任务内使用。

### 依赖、SBOM 与静态分析

- [Dependabot](../.github/dependabot.yml) 每周检查 Go、GitHub Actions 和 Dockerfile。按生态合并补丁更新，主版本单独评审。更新编译器时同步核对 go.mod 的 toolchain、.github/go-version 和 Dockerfile。fork 需要默认分支包含配置，并[显式开启版本更新](https://docs.github.com/en/code-security/how-tos/secure-your-supply-chain/secure-your-dependencies/configure-version-updates#enabling-version-updates-on-forks)。安全更新开关独立于版本更新。
- Release 为每个归档生成一份 `*.cdx.json`。Trivy 在隔离目录中使用 rootfs 模式读取可执行文件，核对 Go 内嵌模块、标准库和编译器版本，记录二进制 SHA256、目标平台、提交和版本。四份 CycloneDX 清单和四个归档共同纳入 `SHA256SUMS`，在真实标签发布时一并上传。镜像清单包含 Debian 和 libpcap，随 `image-audit` 留存。
- Security 每次推送、PR 和手动执行均检查 Go 公告与 CodeQL，定时分别为每天与每周。CodeQL 重新构建包含 CGO 和 libpcap 的 Go 程序，保留 `codeql-go` SARIF。分析失败、报告无效或安全评分达到 7 均阻断，不自动豁免历史高风险发现。依赖升级机器人和来自其他 fork 的 PR 保留只读报告，其他受信事件由单独任务上传并等待 GitHub 处理完成。
