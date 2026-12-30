package quality

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/internal/zerocopy"
	"github.com/packetd/packetd/protocol/phttp2"
)

// Vary both the HPACK block boundary and the TCP segmentation independently.
// The second stream indexes fields introduced by the first one.
func FuzzHTTP2Fragments(f *testing.F) {
	f.Add(uint8(0), []byte{0})
	f.Add(uint8(5), []byte{8, 0, 1, 2})
	f.Add(uint8(23), bytes.Repeat([]byte{0}, 100))
	f.Fuzz(func(t *testing.T, offset uint8, widths []byte) {
		if len(widths) > 256 {
			t.Skip()
		}
		var wire, block bytes.Buffer
		wire.WriteString(http2.ClientPreface)
		fr := http2.NewFramer(&wire, nil)
		require.NoError(t, fr.WriteSettings())
		enc := hpack.NewEncoder(&block)
		var sizes []int
		for _, id := range []uint32{1, 3} {
			block.Reset()
			for _, field := range []hpack.HeaderField{
				{Name: ":method", Value: "GET"},
				{Name: ":scheme", Value: "http"},
				{Name: ":path", Value: "/probe"},
				{Name: ":authority", Value: "demo.test"},
				{Name: "x-route", Value: "one"},
			} {
				require.NoError(t, enc.WriteField(field))
			}
			start := wire.Len()
			cut := int(offset) % (block.Len() + 1)
			require.NoError(t, fr.WriteHeaders(http2.HeadersFrameParam{
				StreamID: id, EndStream: true, BlockFragment: block.Bytes()[:cut],
			}))
			require.NoError(t, fr.WriteContinuation(id, true, block.Bytes()[cut:]))
			sizes = append(sizes, wire.Len()-start)
		}
		d := phttp2.NewDecoder(socket.Tuple{DstPort: 8080}, 8080, common.NewOptions())
		defer d.Free()
		var got []*phttp2.Request
		for wire.Len() > 0 {
			n := wire.Len()
			if len(widths) > 0 {
				n = 1 + int(widths[0])
				widths = widths[1:]
			}
			part := wire.Next(n)
			objects, err := d.Decode(zerocopy.NewBuffer(part), time.Time{})
			require.NoError(t, err)
			for _, obj := range objects {
				got = append(got, obj.Obj.(*phttp2.Request))
			}
			clear(part)
		}
		require.Len(t, got, 2)
		for i, req := range got {
			require.Equal(t, uint32(2*i+1), req.StreamID)
			require.Equal(t, "GET", req.Method)
			require.Equal(t, "/probe", req.Path)
			require.Equal(t, "demo.test", req.Authority)
			require.Equal(t, "one", req.Header.Get("X-Route"))
			require.Equal(t, sizes[i], req.Size)
		}
	})
}
