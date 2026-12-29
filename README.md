<p align="center">
	<img src="./docs/images/packetd.png" height="180px"/>
</p>

<p align="center">
    <em>🚀 packetd 是一个基于 `ebpf` 的高性能无侵入网络观测项目</em>
</p>

## 💡 Overview

[tcpdump](https://www.tcpdump.org/) 是一款强大的网络抓包工具，可以结合 [wireshark](https://www.wireshark.org/) 工具对流量进行分析。但是 tcpdump 缺少了一些现代化观测方案联动的手段，比如生成 traces/metrics/logs。另外 tcpdump 更倾向于作为一种 cli 工具，而不是以 agent 模式持续运行。

**So, packetd is born.**

packetd 支持从数据流中解析出多种应用协议（HTTP/gRPC/MySQL/Redis/Kafka/...），使用请求的来回 **roundtrip** 作为其核心概念，进而衍生出 traces/metrics/roundtrips 数据。

在 HTTP/HTTP2/gPRC 协议中，协议头部信息可以携带 `traceparent` 信息，packetd 会继承其 traceID。

对于无法关联 traceID 的请求，由于缺乏上下文信息，traces 仅能代表当次网络情况的情况，无法关联应用层的 span，更像是一种 event/log 类型的数据，只不过以 traces 的形式组织起来。

packetd 提供了更加现代化的可观测手段，可以无缝地对接现有的观测体系：

- 支持 Prometheus /metrics 路由暴露指标。
- 支持 Prometheus RemoteWrite 协议主动上报 Metrics 数据（如 VictoriaMetrics）。
- 支持 OpenTelemetry 协议上报 traces 数据。

## 🔰 Installation

packetd 使用 `libpcap` 作为其底层监听网络包监听方案，因此先安装该依赖库（大部分操作系统已内置）。

*Debian/Ubuntu*

```shell
$ sudo apt-get install libpcap-dev make gcc
```

*CentOS/Fedora*

```shell
$ sudo yum install libpcap libpcap-devel make gcc
```

*Windows*

Windows 系统需要先安装 [npcap](https://nmap.org/npcap/)。

### Install from sourcecode

使用 `go install` 安装二进制文件。

```shell
$ go install github.com/packetd/packetd@latest
```

### Build from sourcecode

```shell
$ git clone https://github.com/packetd/packetd.git
$ make build
# $ mv packetd /usr/local/bin
```

### Download binary

```shell
# https://github.com/packetd/packetd/releases

# 从 release 上选择最新的版本 比如
# version=x.y.z
$ wget https://github.com/packetd/packetd/releases/download/${version}/packetd-v${version}-linux-amd64.tar.gz
```

### Run in Docker

```shell
# 使用 host network 可以观察主机网络情况
$ docker run --network host packetd/packetd watch --proto 'http;80' --ifaces any --console

# 或者将本地配置文件挂载到容器内
$ docker run --network host -v /my/packetd.yaml:/packetd.yaml packetd/packetd agent --config /packetd.yaml 
```

### Run in Kubernetes

示例部署文件 [deploy.yaml](./docs/fixture/deploy.yaml)，可自行调整其 ConfigMap 内容。

```shell
$ kubectl create ns packetd
$ kubectl apply -f deploy.yaml

# 此操作会部署 Daemonset / ConfigMap / Service / ServiceMonitor 多种资源
$ kubectl get -n packetd ds,cm,service,servicemonitor
NAME                     DESIRED   CURRENT   READY   UP-TO-DATE   AVAILABLE   NODE SELECTOR   AGE
daemonset.apps/packetd   5         5         5       5            5           <none>          9h

NAME                           DATA   AGE
configmap/istio-ca-root-cert   1      9h
configmap/kube-root-ca.crt     1      9h
configmap/packetd              1      9h

NAME              TYPE        CLUSTER-IP      EXTERNAL-IP   PORT(S)    AGE
service/packetd   ClusterIP   ....             <none>        9091/TCP   9h

NAME                                           AGE
servicemonitor.monitoring.coreos.com/packetd   9h
```

## 🚀 Quickstart

packetd 支持 `watch` 和 `agent` 两种运行模式。

***watch mode***

![watch-mode](./docs/images/watch-mode.png)

***agent mode***

![agent-mode](./docs/images/agent-mode.png)

## 🗂 Protocol

packetd 支持的应用层协议列表。

- amqp
- [bolt](./docs/protocols/bolt.md) (V1/V2, SOFA RPC)
- dns
- grpc
- http
- http2
- kafka
- mongodb
- mysql
- postgresql
- redis
- [triple](./docs/protocols/triple.md) (HTTP/2)

### Triple / SOFA RPC

在明文 HTTP/2 服务端口上启用 Triple 解析。macOS 本机示例：

```sh
packetd watch --ifaces lo0 --no-promisc --proto 'triple;50051' --console
```

同一端口只配置一条 triple 规则。顶层 `Proto` 表示配置的解析器。
`Request.Protocol` 在有 Triple 专属头时为 `triple`，仅有通用 gRPC 特征时为
`grpc-compatible`。普通 HTTP 请求不输出。原有 grpc 规则不变。

- 服务名依次取 `tri-service-name`、`sofa_head_target_service` 的接口名、路径中的服务名。
  版本优先取 `tri-service-version`，其次取 SOFA 服务标识中的版本。
- 方法优先取 `sofa_head_method_name`，否则从路径提取。保留去掉查询参数的路径和
  `SofaTarget`，声明与路径不一致时标注 `MetadataConflict`。
- 按连接和 StreamID 配对，每个完整调用输出一次。Size 是各方向 DATA 载荷字节数，
  包含 gRPC 消息前缀，不含 HTTP/2 帧头和填充。不保存正文或完整元数据。
- `HTTPStatus` 与 `GRPCStatus` 分开记录，`Outcome` 与 gRPC 规则一致。
  未完整捕获或取消的流可能没有记录。暂不支持 TLS 解密、HTTP/1 或流内逐条消息解析。

### gRPC 响应状态

`Response.Status` 和指标标签 `response.status_code` 保留 HTTP 状态码。
`Response.GRPCStatus` 记录最终的 gRPC 状态码（字符串），缺失或无效时为 `unknown`。
可选指标标签 `response.grpc_status_code` 单独导出该值。
`Response.Outcome` 区分 `success`、`rpc_error`、`transport_error` 和 `unknown`。
例如 HTTP 200 搭配 grpc-status 5 表示 RPC 失败。默认不输出 grpc-message。

### Bolt / SOFA RPC

指定明文 Bolt 服务端口，以下示例监听 macOS 回环网卡：

```sh
packetd watch --ifaces lo0 --no-promisc --proto 'bolt;12200' --console
```

支持 Bolt V1、V2 与可选 CRC32。按连接和 RequestID 配对，忽略心跳和单向调用。
Service 优先取 `service`，其次取 `sofa_head_target_service`，Method 取 `sofa_head_method_name`。
Size 为正文长度（字节），Timeout 单位为毫秒，Codec 为线上编码编号。
不保存正文或完整 Header。Status 是 Bolt 响应码，未解析业务正文时 BusinessStatus 为 `unknown`。

每个连接最多保留 4096 个待匹配 ID，按抓包时间保留 60 秒。单帧上限为 64 MiB。
可在具备抓包权限的本机运行 `make build` 和 `python3 protocol/pbolt/testdata/loopback.py ./packetd lo0`
验证回环流量（Linux 使用 `lo`）。

## 🔍 Observability

packetd 遵循了 Prometheus 以及 OpenTelemetry 社区的 metrics/traces 设计规范。

可通过配置文件的开关选择是否打开数据的上报功能：

* 协议指标位于 `/protocol/metrics`，运行与抓包诊断位于 `/metrics`。协议指标也支持 remote write。
* traces 提供了 OT HTTP exporter 上报方案。
* roundtrips 可以搭配 ELK 方案进行持久化和检索。

### Bolt 与 Triple 联合观测

[本地 Agent 配置](./docs/rpc-agent.yaml) 同时监听回环网卡上的 12200 和 50051 端口。
先启动本地 OTLP/HTTP 接收器，或将 `exporter.traces.enabled` 设为 false。
按需调整端口和网卡，然后运行以下命令。

```sh
./packetd agent --config docs/rpc-agent.yaml
# 产生 RPC 流量后，在另一个终端执行
curl -s http://127.0.0.1:9091/protocol/metrics | grep -E '^(bolt|triple)_'
```

[指标、追踪与诊断说明](./docs/rpc.md) 包含状态含义、标签上限和 PromQL 示例。

**Prometheus + Grafana**

![grafana-prometheus](./docs/images/grafana1.png)

**OpenTelemetry + Jaeger**

![jaeger](./docs/images/jaeger.png)

**Elasticsearch + Kibana**

![kibana](./docs/images/kibana.png)

## 📍 Links

* [快速上手](./docs/quickstart.md)
* [架构设计](./docs/design.md)
* [协议开发指南](./docs/protocols/README.md)
* [配置选项](./cmd/static/packetd.reference.yaml)
* [可观测数据](./docs/observability.md)
* [API](./docs/api.md)
* [性能压测](./docs/performance.md)

## 🚦 Roadmap

- 支更多协议主流协议。
- 支持采样处理器，维度清洗处理器等。
- 提供 helm-charts 部署模式。
- 构建 Kubernetes Operator，实现 Service 端口协议自发现以及 Workload 信息标签关联。
- 构建 mcp 工具，支持对网络流量进行智能分析？

## 🤔 FQA

***# Q: 是否能处理 TCP 数据流丢包重组问题？***

**不能。**

packetd 是**完全流式**的解析，这也是 packetd 有着良好性能的原因。

- packetd 是面对海量网络流量而设计的，性能是第一原则，缓存数据包会带来大量的计算资源开销。
- 数据包重组是内核的 TCP 栈实现的，应用层的 packetd 进程不持有 FD，且缺乏一些关键的上下文信息，实现难度大。

packetd 使用网卡监方案，因此在网络较差的环境或者在面临海量数据包的时候，应用层会出现丢包现象，调大 buffer 区**一定程度上缓解**丢包情况带来的准确率下降问题。

***# Q: 是否能解析 TLS 链接？***

**不能。**

TLS 数据包的解析需要握手的相关证书信息，从数据包本身是无法推断其内容的，因此 packetd 仅面向**未加密的链接数据流**。

理论上可以使用 `uprobe` 在程序即将写入内核前，即还没对数据包进行加密前进行插桩，那这样就得为**不同的语言不同的版本实现不同的插桩逻辑**，且不保证一定能实现，收益较低。 

***# Q: 为什么选择了 libpcap 而不是更现代的 XDP/TC 等方案？***

**兼容性考量**

libpcap 支持了几乎所有的主流 Linux 发行版（Linux2.2+），有着良好兼容性，而像 XDP/TC 有较高的内核版本要求。

以下表格来自 [pktstat-bpf](https://github.com/dkorunic/pktstat-bpf/blob/main/README.md) 项目文档。

> The following table maps features, requirements and expected performance for described modes:

| Capture type                                        | Ingress | Egress | Performance    | Process tracking | Kernel required | SmartNIC required |
| --------------------------------------------------- | ------- | ------ | -------------- | ---------------- | --------------- | ----------------- |
| Generic [PCAP](https://github.com/dkorunic/pktstat) | Yes     | Yes    | Low            | No               | Any             | No                |
| [AF_PACKET](https://github.com/dkorunic/pktstat)    | Yes     | Yes    | Medium         | No               | v2.2            | No                |
| KProbes                                             | Yes     | Yes    | Medium+        | **Yes**          | v4.1            | No                |
| CGroup (SKB)                                        | Yes     | Yes    | Medium+        | Partial          | v4.10           | No                |
| TC (SchedACT)                                       | Yes     | Yes    | **High**       | No               | v6.6            | No                |
| XDP Generic                                         | Yes     | **No** | **High**       | No               | v5.9            | No                |
| XDP Native                                          | Yes     | **No** | **Very high**  | No               | v5.9            | No                |
| XDP Offloaded                                       | Yes     | **No** | **Wire speed** | No               | v5.9            | **Yes**           |

packetd 也尝试过 XDP 的方案，但性能对比 `AF_PACKET` **没有量级上的提升**，最终在 Linux 上还是仅保留了 `AF_PACKE` 方案。

对于非 Linux 系统（Windows/Darwin/..）`PCAP` 方案也均能支持。综合评估下来，`libpcap` 是一个可接受的方案。

**BPF-Filter 支持**

libpcap 提供了一套 [filter](https://www.tcpdump.org/manpages/pcap-filter.7.html) 语法，可以灵活地对数据包在内核态进行筛选过滤，避免多余的数据包复制开销。

如果使用其他方案就得重新实现一套类似的语法以减少数据拷贝开销。

***# Q: 为什么无法发现任何网卡？***

packetd 可能需要特权模式运行，如果报错可尝试使用 sysadmin 权限运行，如 `root` / `Administrator`。

## 🔖 License

Apache [©packetd](https://github.com/packetd/packetd/blob/master/LICENSE)
