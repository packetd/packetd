package quality

import (
	"testing"
	"time"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/protocol"
	"github.com/packetd/packetd/protocol/pgrpc"
	"github.com/packetd/packetd/protocol/phttp2"
)

type exchangeBench struct {
	conn           protocol.Conn
	client, server socket.TCPSegment
	out            chan socket.RoundTrip
	grpc           bool
}

func newExchangeBench(tb testing.TB, grpc bool) *exchangeBench {
	tb.Helper()
	newPool := phttp2.NewConnPool
	if grpc {
		newPool = pgrpc.NewConnPool
	}
	pool := newPool(common.NewOptions())
	tb.Cleanup(pool.Clean)
	conn := pool.GetOrCreate(benchTuple, 8080)
	if conn == nil {
		tb.Fatal("benchmark connection unavailable")
	}
	t0 := time.Unix(1700000000, 0)
	return &exchangeBench{
		conn:   conn,
		client: socket.TCPSegment{Tuple: benchTuple, Seq: 1001, Time: t0},
		server: socket.TCPSegment{Tuple: benchTuple.Mirror(), Seq: 2001, Time: t0.Add(time.Millisecond)},
		out:    make(chan socket.RoundTrip, phttp2.MaxConcurrentStreams+1),
		grpc:   grpc,
	}
}

func (s *exchangeBench) send(tb testing.TB, segment *socket.TCPSegment, w wireBatch, id uint32) {
	w.setFirst(id)
	segment.Payload = w.data
	if err := s.conn.OnL4Packet(segment, s.out); err != nil {
		tb.Fatal(err)
	}
	segment.Seq += uint32(len(w.data))
}

// Keep all requests in flight before responding in reverse order. Check IDs on
// both sides so dropping a stream or matching by arrival order fails the run.
func (s *exchangeBench) round(tb testing.TB, q, r wireBatch, first uint32, streams int) {
	for j := 0; j < streams; j++ {
		s.send(tb, &s.client, q, first+uint32(2*j))
	}
	for j := streams - 1; j >= 0; j-- {
		id := first + uint32(2*j)
		s.send(tb, &s.server, r, id)
		if len(s.out) != 1 {
			tb.Fatalf("stream %d yielded %d pairs", id, len(s.out))
		}
		rt := <-s.out
		if s.grpc {
			req, res := rt.Request().(*pgrpc.Request), rt.Response().(*pgrpc.Response)
			if req.StreamID != id || res.StreamID != id || req.Service != "demo.Health.Check" || res.Status != "200" ||
				res.Metadata.Get("Content-Type") != "application/grpc" || req.Size != len(q.data) || res.Size != len(r.data) {
				tb.Fatalf("incomplete gRPC pair on stream %d", id)
			}
		} else {
			req, res := rt.Request().(*phttp2.Request), rt.Response().(*phttp2.Response)
			if req.StreamID != id || res.StreamID != id || req.Path != "/demo.Health/Check" || res.Status != "200" ||
				res.Header.Get("Content-Type") != "application/json" || req.Size != len(q.data) || res.Size != len(r.data) {
				tb.Fatalf("incomplete HTTP/2 pair on stream %d", id)
			}
		}
	}
}

func (s *exchangeBench) warm(tb testing.TB, mode string) (wireBatch, wireBatch) {
	tb.Helper()
	q0, q := encodeHeaders(tb, mode, false, s.grpc)
	r0, r := encodeHeaders(tb, mode, true, s.grpc)
	s.round(tb, makeBatch(tb, q0, false, s.grpc, 128), makeBatch(tb, r0, true, s.grpc, 128), 1, 1)
	return makeBatch(tb, q, false, s.grpc, 128), makeBatch(tb, r, true, s.grpc, 128)
}

var exchangeCases = []struct {
	name, mode string
	grpc       bool
	streams    int
}{
	{"HTTP2", "Indexed", false, 1},
	{"HTTP2Literal", "Literal", false, 1},
	{"HTTP2Reverse100", "Indexed", false, 100},
	{"GRPC", "Indexed", true, 1},
	{"GRPCLiteral", "Literal", true, 1},
	{"GRPCReverse100", "Indexed", true, 100},
}

func TestBenchmarkRoundTrips(t *testing.T) {
	for _, tc := range exchangeCases {
		t.Run(tc.name, func(t *testing.T) {
			s := newExchangeBench(t, tc.grpc)
			q, r := s.warm(t, tc.mode)
			s.round(t, q, r, 3, tc.streams)
			s.round(t, q, r, 3+uint32(2*tc.streams), tc.streams)
		})
	}
}

func BenchmarkRoundTrip(b *testing.B) {
	for _, tc := range exchangeCases {
		b.Run(tc.name, func(b *testing.B) {
			s := newExchangeBench(b, tc.grpc)
			q, r := s.warm(b, tc.mode)
			b.ReportAllocs()
			b.SetBytes(int64((len(q.data) + len(r.data)) * tc.streams))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				s.round(b, q, r, 3+uint32(2*i*tc.streams), tc.streams)
			}
			b.StopTimer()
			b.ReportMetric(float64(tc.streams), "calls/op")
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*tc.streams), "ns/call")
		})
	}
}
