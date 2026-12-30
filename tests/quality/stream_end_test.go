package quality

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/packetd/packetd/protocol/pgrpc"
	"github.com/packetd/packetd/protocol/phttp2"
)

func TestEarlyResponseBeforeRequestEnd(t *testing.T) {
	for name, grpc := range map[string]bool{"gRPC": true, "HTTP2": false} {
		t.Run(name, func(t *testing.T) {
			s := newExchangeBench(t, grpc)
			req, _ := encodeHeaders(t, "Literal", false, grpc)
			var client, server, block bytes.Buffer
			q := http2.NewFramer(&client, nil)
			r := http2.NewFramer(&server, nil)
			require.NoError(t, q.WriteHeaders(http2.HeadersFrameParam{StreamID: 1, EndHeaders: true, BlockFragment: req}))
			initial := client.Len()
			require.NoError(t, q.WriteData(1, true, make([]byte, 5)))
			fields := []hpack.HeaderField{{Name: ":status", Value: "413"}}
			if grpc {
				fields = []hpack.HeaderField{{Name: ":status", Value: "200"}, {Name: "content-type", Value: "application/grpc"}, {Name: "grpc-status", Value: "7"}}
			}
			enc := hpack.NewEncoder(&block)
			for _, f := range fields {
				require.NoError(t, enc.WriteField(f))
			}
			require.NoError(t, r.WriteHeaders(http2.HeadersFrameParam{StreamID: 1, EndStream: true, BlockFragment: block.Bytes()[:1]}))
			require.NoError(t, r.WriteContinuation(1, true, block.Bytes()[1:]))
			s.send(t, &s.client, wireBatch{data: client.Bytes()[:initial]}, 1)
			s.send(t, &s.server, wireBatch{data: server.Bytes()}, 1)
			require.Empty(t, s.out)
			s.client.Time = s.server.Time.Add(time.Millisecond)
			s.send(t, &s.client, wireBatch{data: client.Bytes()[initial:]}, 1)
			require.Len(t, s.out, 1, "early response for grpc=%t", grpc)
			got := <-s.out
			require.Equal(t, time.Millisecond, got.Duration())
			if grpc {
				require.Equal(t, "7", got.Response().(*pgrpc.Response).Metadata.Get("Grpc-Status"))
				require.Equal(t, 7, got.Response().(*pgrpc.Response).GRPCStatusCode)
			} else {
				require.Equal(t, "413", got.Response().(*phttp2.Response).Status)
			}
		})
	}
}

func TestCoarseCaptureTimestamps(t *testing.T) {
	for _, delta := range []time.Duration{0, -time.Microsecond, time.Microsecond} {
		t.Run(delta.String(), func(t *testing.T) {
			s := newExchangeBench(t, false)
			q, _ := encodeHeaders(t, "Literal", false, false)
			r, _ := encodeHeaders(t, "Literal", true, false)
			s.server.Time = s.client.Time.Add(delta)
			s.send(t, &s.client, makeBatch(t, q, false, false, 128), 1)
			s.send(t, &s.server, makeBatch(t, r, true, false, 128), 1)
			if delta < 0 {
				require.Empty(t, s.out)
				return
			}
			require.Len(t, s.out, 1)
			require.Equal(t, delta, (<-s.out).Duration())
		})
	}
}
