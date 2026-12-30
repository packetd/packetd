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
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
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
	t.Run("default", func(t *testing.T) { runLive(t, false) })
	t.Run("migration_and_recovery", func(t *testing.T) { runLive(t, true) })
}

func runLive(t *testing.T, migrate bool) {
	grpcConfig := `requireLabels: ["response.status_code"]`
	wantLabels := map[string]string{"http": `method="GET",status_code="200"`, "grpc": `status_code="7"`}
	retries := 0
	if migrate {
		grpcConfig = `statusCodeMode: http
        requireLabels: ["request.service", "response.status_code", "response.grpc_status_code", "response.http_status_code"]`
		wantLabels["grpc"] = `grpc_status_code="7",http_status_code="200",service="demo.Health.Check",status_code="200"`
		retries = 2
	}
	var attempts atomic.Int32
	receipt := ptraceotlp.NewExportResponse()
	receipt.PartialSuccess().SetRejectedSpans(1)
	partial, err := receipt.MarshalProto()
	require.NoError(t, err)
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
		// Reject one span on the first retry. Later batches, if the flush
		// interval split the traffic, succeed normally.
		if migrate {
			switch attempts.Add(1) {
			case 1:
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			case 2:
				w.Header().Set("Content-Type", "application/x-protobuf")
				_, _ = w.Write(partial)
			}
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
        %s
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
    maxRetries: %d
  roundtrips:
    enabled: true
    console: true
`, endpoint, iface, rules.String(), grpcConfig, receiver.URL, retries)
	path := filepath.Join(t.TempDir(), "agent.yaml")
	require.NoError(t, os.WriteFile(path, []byte(config), 0600))
	log, stop := start(t, "agent", "--config", path)
	client := http.Client{Timeout: time.Second}
	scrape := func(route string) string {
		r, err := client.Get("http://" + endpoint + route)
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
		return bytes.Contains(b, []byte("sniffer add device")) && scrape("/protocol/metrics") != ""
	}, 10*time.Second, 100*time.Millisecond)
	checkExport := func(accepted, rejected, retries int) {
		t.Helper()
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			lines := strings.Split(scrape("/metrics"), "\n")
			for result, n := range map[string]int{"accepted": accepted, "rejected": rejected, "unconfirmed": 0} {
				assert.Contains(c, lines, fmt.Sprintf(`packetd_trace_export_spans_total{result="%s"} %d`, result, n))
			}
			assert.Contains(c, lines, fmt.Sprintf("packetd_trace_export_retries_total %d", retries))
			assert.Contains(c, lines, "packetd_trace_export_warnings_total 0")
		}, 3*time.Second, 100*time.Millisecond)
	}
	checkExport(0, 0, 0)
	for _, send := range sends {
		send()
	}
	require.Eventually(t, func() bool {
		rows, err := records(log)
		return err == nil && len(rows) >= len(cases)
	}, 10*time.Second, 100*time.Millisecond)
	rows := assertCalls(t, log, cases)
	var metrics string
	require.Eventually(t, func() bool {
		metrics = scrape("/protocol/metrics")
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
		assertMetrics(t, metrics, r, wantLabels[r["Proto"].(string)])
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
	if migrate {
		checkExport(len(cases)-1, 1, 1)
	} else {
		checkExport(len(cases), 0, 0)
	}
	stop()
	assertCalls(t, log, cases)
	require.Empty(t, payloads, "unexpected additional OTLP batches at shutdown")
}

// Each protocol has exactly one series and one complete call in this isolated agent.
func assertMetrics(t *testing.T, metrics string, r row, labels string) {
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
	got, err := metricSamples(metrics, proto, labels, want)
	require.NoError(t, err)
	for name, expected := range want {
		require.Contains(t, got, name, "missing %s metric", proto)
		require.InDelta(t, expected, got[name], 0.000001, "%s_%s", proto, name)
	}
}

// The fixture uses only simple label values. Compare the entire label set
// independent of order, and reject extra series for any asserted metric.
func metricSamples(metrics, proto, labels string, want map[string]float64) (map[string]float64, error) {
	got := make(map[string]float64)
	for _, line := range strings.Split(metrics, "\n") {
		if !strings.HasPrefix(line, proto+"_") {
			continue
		}
		fields := strings.Fields(strings.TrimPrefix(line, proto+"_"))
		if len(fields) == 0 {
			continue
		}
		name, raw, hasLabels := strings.Cut(fields[0], "{")
		if _, ok := want[name]; !ok {
			continue
		}
		if _, duplicate := got[name]; duplicate {
			return nil, fmt.Errorf("duplicate series for %s_%s: %s", proto, name, line)
		}
		if len(fields) != 2 || (hasLabels && !strings.HasSuffix(raw, "}")) {
			return nil, fmt.Errorf("invalid sample: %s", line)
		}
		pairs := strings.Split(strings.TrimSuffix(raw, "}"), ",")
		slices.Sort(pairs)
		if strings.Join(pairs, ",") != labels {
			return nil, fmt.Errorf("unexpected labels on %s, want %s", line, labels)
		}
		value, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			return nil, err
		}
		got[name] = value
	}
	return got, nil
}

func TestMetricSamplesRejectDuplicateOrUnexpectedSeries(t *testing.T) {
	want := map[string]float64{"requests_total": 1}
	one := `http_requests_total{status_code="200",method="GET"} 1`
	const labels = `method="GET",status_code="200"`
	got, err := metricSamples(one, "http", labels, want)
	require.NoError(t, err)
	require.Equal(t, want, got)
	for _, extra := range []string{
		`http_requests_total{method="GET",status_code="200"} 999`,
		`http_requests_total{method="GET",status_code="200",extra="one"} 1`,
		`http_requests_total{status_code="200"} 1`,
	} {
		_, err = metricSamples(one+"\n"+extra, "http", labels, want)
		require.Error(t, err)
	}
	_, err = metricSamples("dns_requests_total 1\ndns_requests_total 999", "dns", "", want)
	require.ErrorContains(t, err, "duplicate series")
	_, err = metricSamples(`grpc_requests_total{status_code="200"} 1`, "grpc", `status_code="7"`, want)
	require.ErrorContains(t, err, "unexpected labels")
}
