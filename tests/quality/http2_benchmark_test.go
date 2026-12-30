package quality

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/internal/zerocopy"
	"github.com/packetd/packetd/protocol/phttp2"
)

// Build frames once. Each iteration advances the stream IDs in all frame headers.
type wireBatch struct {
	data []byte
	ids  []int
}

func (w wireBatch) setFirst(first uint32) {
	for _, pos := range w.ids {
		binary.BigEndian.PutUint32(w.data[pos:], first)
	}
}

func encodeHeaders(tb testing.TB, mode string, response, grpc bool) ([]byte, []byte) {
	tb.Helper()
	var buf bytes.Buffer
	enc := hpack.NewEncoder(&buf)
	encode := func() []byte {
		buf.Reset()
		add := func(name, value string) {
			if err := enc.WriteField(hpack.HeaderField{Name: name, Value: value, Sensitive: mode == "Literal"}); err != nil {
				tb.Fatal(err)
			}
		}
		if response {
			add(":status", "200")
			add("server", "demo-api")
		} else {
			add(":method", "POST")
			add(":scheme", "http")
			add(":authority", "demo.test")
			add(":path", "/demo.Health/Check")
			add("user-agent", "benchmark/1.0")
			add("x-request-id", "request-1234")
			add("te", "trailers")
		}
		if grpc {
			add("content-type", "application/grpc")
		} else {
			add("content-type", "application/json")
		}
		add("x-region", "east")
		if mode == "Wide" {
			for i := 0; i < 24; i++ {
				add(fmt.Sprintf("x-meta-%02d", i), fmt.Sprintf("value-%02d", i))
			}
		}
		return bytes.Clone(buf.Bytes())
	}
	// The second block can index entries inserted by the first.
	return encode(), encode()
}

func makeBatch(tb testing.TB, block []byte, response, grpc bool, size int) wireBatch {
	tb.Helper()
	var buf bytes.Buffer
	var w wireBatch
	f := http2.NewFramer(&buf, nil)
	record := func() { w.ids = append(w.ids, buf.Len()+5) }
	record()
	if err := f.WriteHeaders(http2.HeadersFrameParam{StreamID: 1, EndHeaders: true, BlockFragment: block}); err != nil {
		tb.Fatal(err)
	}
	body := bytes.Repeat([]byte{' '}, size)
	if grpc {
		body = make([]byte, 5)
	}
	record()
	if err := f.WriteData(1, !(grpc && response), body); err != nil {
		tb.Fatal(err)
	}
	if grpc && response {
		// Keep both keys so the same valid exchange completes on pre-fix revisions.
		var trailer bytes.Buffer
		enc := hpack.NewEncoder(&trailer)
		for _, field := range []hpack.HeaderField{
			{Name: "grpc-status", Value: "0", Sensitive: true},
			{Name: "grpc-message", Value: "", Sensitive: true},
		} {
			if err := enc.WriteField(field); err != nil {
				tb.Fatal(err)
			}
		}
		record()
		if err := f.WriteHeaders(http2.HeadersFrameParam{StreamID: 1, EndHeaders: true, EndStream: true, BlockFragment: trailer.Bytes()}); err != nil {
			tb.Fatal(err)
		}
	}
	w.data = buf.Bytes()
	return w
}

func BenchmarkDecodeHTTP2(b *testing.B) {
	for _, mode := range []string{"Indexed", "Literal", "Wide", "SplitData16KiB"} {
		b.Run(mode, func(b *testing.B) {
			first, next := encodeHeaders(b, mode, false, false)
			d := phttp2.NewDecoder(benchTuple, 8080, common.NewOptions())
			defer d.Free()
			r := zerocopy.NewBuffer(makeBatch(b, first, false, false, 128).data)
			t0 := time.Unix(1700000000, 0)
			if out, err := d.Decode(r, t0); err != nil || len(out) != 1 {
				b.Fatalf("warmup returned %d objects, error %v", len(out), err)
			}
			size := 128
			if mode == "SplitData16KiB" {
				size = 16 << 10
			}
			w := makeBatch(b, next, false, false, size)
			b.ReportAllocs()
			b.SetBytes(int64(len(w.data)))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				id := uint32(3 + 2*i)
				w.setFirst(id)
				data := w.data
				if mode == "SplitData16KiB" {
					cut := len(data) - size/2
					r.Write(data[:cut])
					if out, err := d.Decode(r, t0); err != nil || len(out) != 0 {
						b.Fatal("partial DATA completed the stream", err)
					}
					data = data[cut:]
				}
				r.Write(data)
				out, err := d.Decode(r, t0)
				if err != nil || len(out) != 1 {
					b.Fatalf("stream %d returned %d objects, error %v", id, len(out), err)
				}
				req := out[0].Obj.(*phttp2.Request)
				if req.StreamID != id || req.Path != "/demo.Health/Check" || req.Size != len(w.data) || req.Header.Get("X-Region") != "east" {
					b.Fatalf("incomplete request on stream %d", id)
				}
				if mode == "Wide" && req.Header.Get("X-Meta-23") != "value-23" {
					b.Fatalf("missing wide header fields on stream %d", id)
				}
			}
			b.StopTimer()
		})
	}
}
