package integration

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
)

func listen(t *testing.T) *net.TCPListener {
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func bind(t *testing.T, c *exchange) func() {
	if c.protocol == "dns" {
		s, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		require.NoError(t, err)
		t.Cleanup(func() { _ = s.Close() })
		c.port = s.LocalAddr().(*net.UDPAddr).Port
		return func() {
			conn, err := net.DialUDP("udp4", nil, s.LocalAddr().(*net.UDPAddr))
			require.NoError(t, err)
			defer func() { _ = conn.Close() }()
			deadline := time.Now().Add(2 * time.Second)
			require.NoError(t, s.SetDeadline(deadline))
			require.NoError(t, conn.SetDeadline(deadline))
			_, err = conn.Write(c.request)
			require.NoError(t, err)
			buf := make([]byte, 512)
			n, addr, err := s.ReadFromUDP(buf)
			require.NoError(t, err)
			require.Equal(t, c.request, buf[:n])
			_, err = s.WriteToUDP(c.response, addr)
			require.NoError(t, err)
			n, err = conn.Read(buf)
			require.NoError(t, err)
			require.Equal(t, c.response, buf[:n])
		}
	}
	l := listen(t)
	c.port = l.Addr().(*net.TCPAddr).Port
	return func() {
		client, err := net.DialTimeout("tcp4", l.Addr().String(), 2*time.Second)
		require.NoError(t, err)
		defer func() { _ = client.Close() }()
		server, err := l.Accept()
		require.NoError(t, err)
		defer func() { _ = server.Close() }()
		deadline := time.Now().Add(2 * time.Second)
		require.NoError(t, client.SetDeadline(deadline))
		require.NoError(t, server.SetDeadline(deadline))
		send := func(src, dst net.Conn, data []byte) {
			_, err := src.Write(data)
			require.NoError(t, err)
			b := make([]byte, len(data))
			_, err = io.ReadFull(dst, b)
			require.NoError(t, err)
			require.Equal(t, data, b)
		}
		send(client, server, c.request)
		send(server, client, c.response)
	}
}

func TestLive(t *testing.T) {
	if os.Getenv("PACKETD_LIVE") != "1" {
		t.Skip("use make test-e2e with loopback capture access")
	}
	payloads := make(chan []byte, 32)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/traces" || r.Header.Get("Content-Type") != "application/x-protobuf" {
			http.Error(w, "unexpected OTLP request", http.StatusBadRequest)
			return
		}
		b, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		select {
		case payloads <- b:
		default:
			http.Error(w, "too many batches", http.StatusTooManyRequests)
		}
	}))
	defer func() { receiver.Close() }()
	addr := listen(t)
	endpoint := addr.Addr().String()
	require.NoError(t, addr.Close())
	iface := "lo"
	if runtime.GOOS == "darwin" {
		iface = "lo0"
	}
	cases := examples(t)
	var sends []func()
	var rules strings.Builder
	for i := range cases {
		sends = append(sends, bind(t, &cases[i]))
		c := cases[i]
		fmt.Fprintf(&rules, "      - name: %s\n        protocol: %s\n        ports: [%d]\n", c.protocol, c.protocol, c.port)
	}
	config := fmt.Sprintf(`server:
  enabled: true
  address: "%s"
  timeout: 1m
logger:
  stdout: true
  level: info
controller:
sniffer:
  ifaces: %s
  noPromisc: true
  protocols:
    rules:
%s
processor:
  - name: roundtripstometrics
    config:
      http:
        requireLabels: ["request.method", "response.status_code"]
      grpc:
        requireLabels: ["response.status_code"]
  - name: roundtripstotraces
    config: {}
pipeline:
  - name: metrics/test
    processors: [roundtripstometrics]
  - name: traces/test
    processors: [roundtripstotraces]
metricsStorage:
  enabled: true
  expired: 5m
  vmHistogram: false
exporter:
  metrics:
    enabled: false
  traces:
    enabled: true
    endpoint: %s/v1/traces
    batch: 32
    interval: 1s
    timeout: 5s
  roundtrips:
    enabled: true
    console: true
`, endpoint, iface, rules.String(), receiver.URL)
	path := filepath.Join(t.TempDir(), "agent.yaml")
	require.NoError(t, os.WriteFile(path, []byte(config), 0600))
	log := start(t, "agent", "--config", path)
	client := http.Client{Timeout: time.Second}
	scrape := func() string {
		r, err := client.Get("http://" + endpoint + "/protocol/metrics")
		if err != nil {
			return ""
		}
		defer func() { _ = r.Body.Close() }()
		b, _ := io.ReadAll(r.Body)
		if r.StatusCode != 200 {
			return ""
		}
		return "ready\n" + string(b)
	}
	require.Eventually(t, func() bool {
		b, _ := os.ReadFile(log)
		return bytes.Contains(b, []byte("sniffer add device")) && scrape() != ""
	}, 10*time.Second, 100*time.Millisecond)
	for _, send := range sends {
		send()
	}
	assertCalls(t, log, cases)
	rows, err := records(log)
	require.NoError(t, err)
	var metrics string
	require.Eventually(t, func() bool {
		metrics = scrape()
		for _, c := range cases {
			if !strings.Contains(metrics, c.protocol+"_requests_total") {
				return false
			}
		}
		return true
	}, 6*time.Second, 100*time.Millisecond, "missing protocol metrics")
	byPort := make(map[int64]row)
	for _, r := range rows {
		response := r["Response"].(map[string]any)
		port := int64(response["Port"].(float64))
		byPort[port] = r
		assertMetrics(t, metrics, r)
	}
	deadline := time.After(8 * time.Second)
	count := 0
	for count < len(cases) {
		select {
		case b := <-payloads:
			req := ptraceotlp.NewExportRequest()
			require.NoError(t, req.UnmarshalProto(b))
			rs := req.Traces().ResourceSpans()
			for i := 0; i < rs.Len(); i++ {
				scopes := rs.At(i).ScopeSpans()
				for j := 0; j < scopes.Len(); j++ {
					spans := scopes.At(j).Spans()
					count += spans.Len()
					for k := 0; k < spans.Len(); k++ {
						span := spans.At(k)
						attr := span.Attributes().AsRaw()
						port := attr["server.port"].(int64)
						require.Contains(t, byPort, port)
						r := byPort[port]
						delete(byPort, port)
						elapsed, err := time.ParseDuration(r["Duration"].(string))
						require.NoError(t, err)
						require.InDelta(t, elapsed.Nanoseconds(), int64(span.EndTimestamp()-span.StartTimestamp()), 1000)
						prefix := map[string]string{"dns": "dns", "http": "http", "http2": "http", "grpc": "rpc", "redis": "db"}[r["Proto"].(string)]
						for _, side := range []string{"Request", "Response"} {
							size := int64(r[side].(map[string]any)["Size"].(float64))
							require.Equal(t, size, attr[prefix+"."+strings.ToLower(side)+".size"])
						}
						if r["Proto"] == "grpc" {
							require.Equal(t, int64(7), attr["rpc.grpc.status_code"])
							require.Equal(t, int64(200), attr["http.response.status_code"])
							require.Equal(t, ptrace.StatusCodeError, span.Status().Code())
						}
						if r["Proto"] != "http" {
							continue
						}
						require.Equal(t, "/probe", attr["url.full"])
						require.Equal(t, "GET", span.Name())
						require.Equal(t, int64(200), attr["http.response.status_code"])
						require.Equal(t, int64(4), attr["http.response.size"])
						require.Equal(t, "0123456789abcdef0123456789abcdef", span.TraceID().String())
						require.Equal(t, "0123456789abcdef", span.ParentSpanID().String())

					}
				}
			}
		case <-deadline:
			t.Fatalf("received %d spans, want %d", count, len(cases))
		}
	}
	require.Equal(t, len(cases), count)
	require.Empty(t, byPort)
}

// Each protocol has exactly one series and one complete call in this isolated agent.
func assertMetrics(t *testing.T, metrics string, r row) {
	t.Helper()
	proto := r["Proto"].(string)
	elapsed, err := time.ParseDuration(r["Duration"].(string))
	require.NoError(t, err)
	want := map[string]float64{
		"requests_total":                 1,
		"request_duration_seconds_count": 1,
		"request_duration_seconds_sum":   elapsed.Seconds(),
		"request_body_bytes_count":       1,
		"response_body_bytes_count":      1,
		"request_body_bytes_sum":         r["Request"].(map[string]any)["Size"].(float64),
		"response_body_bytes_sum":        r["Response"].(map[string]any)["Size"].(float64),
	}
	for _, line := range strings.Split(metrics, "\n") {
		if !strings.HasPrefix(line, proto+"_") {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(line, proto+"_"), "{")
		name, _, _ = strings.Cut(name, " ")
		expected, ok := want[name]
		if !ok {
			continue
		}
		if proto == "http" {
			require.Contains(t, line, `method="GET"`)
			require.Contains(t, line, `status_code="200"`)
		}
		if proto == "grpc" {
			require.Contains(t, line, `status_code="7"`)
		}
		fields := strings.Fields(line)
		got, err := strconv.ParseFloat(fields[len(fields)-1], 64)
		require.NoError(t, err)
		require.InDelta(t, expected, got, 0.000001, line)
		delete(want, name)
	}
	require.Empty(t, want, "missing %s metrics", proto)
}
