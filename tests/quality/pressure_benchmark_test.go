package quality

import (
	"bytes"
	"testing"

	"golang.org/x/net/http2"

	"github.com/packetd/packetd/protocol/phttp2"
)

// Keep the harness usable on the comparison revision. The reset correctness
// tests independently assert completion of a long-lived, unrelated stream.
func BenchmarkRoundTripPressure(b *testing.B) {
	for _, mode := range []string{"OneWay", "PartialTable", "ServerCancel", "ClientCancel", "EarlyReset"} {
		b.Run(mode, func(b *testing.B) {
			s := newExchangeBench(b, false)
			q, _ := s.warm(b, "Indexed")
			// Stop after HEADERS. Omitting DATA leaves the request open.
			open := wireBatch{data: q.data[:q.ids[1]-5], ids: q.ids[:1]}
			early := makeBatch(b, []byte("\x08\x03413"), true, false, 0)
			var buf bytes.Buffer
			code := http2.ErrCodeCancel
			if mode == "EarlyReset" {
				code = http2.ErrCodeNo
			}
			if err := http2.NewFramer(&buf, nil).WriteRSTStream(1, code); err != nil {
				b.Fatal(err)
			}
			reset := wireBatch{data: buf.Bytes(), ids: []int{5}}
			run := func(id uint32) {
				switch mode {
				case "OneWay":
					s.send(b, &s.client, q, id)
				case "PartialTable":
					s.send(b, &s.client, open, id)
				case "ServerCancel":
					s.send(b, &s.client, q, id)
					s.send(b, &s.server, reset, id)
				case "ClientCancel", "EarlyReset":
					s.send(b, &s.client, open, id)
					s.send(b, &s.server, early, id)
					if mode == "ClientCancel" {
						s.send(b, &s.client, reset, id)
					} else {
						s.send(b, &s.server, reset, id)
					}
				}
				if len(s.out) > 0 {
					b.Fatalf("unexpected pair on incomplete stream %d", id)
				}
			}
			for i := range phttp2.MaxConcurrentStreams {
				run(3 + 2*uint32(i))
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				run(3 + 2*uint32(i+phttp2.MaxConcurrentStreams))
			}
		})
	}
}
