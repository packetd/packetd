package quality

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/confengine"
	"github.com/packetd/packetd/internal/zerocopy"
	"github.com/packetd/packetd/protocol"
	"github.com/packetd/packetd/protocol/pdns"
	"github.com/packetd/packetd/protocol/phttp"
	"github.com/packetd/packetd/protocol/phttp2"
)

func TestExamples(t *testing.T) {
	_, err := confengine.LoadConfigPath("../../cmd/static/packetd.reference.yaml")
	require.NoError(t, err)
	paths, err := filepath.Glob("../../docs/roundtrips/*.json")
	require.NoError(t, err)
	require.NotEmpty(t, paths)
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			raw, err := os.ReadFile(path)
			require.NoError(t, err)
			var r struct {
				Request, Response map[string]any
				Duration          string
			}
			require.NoError(t, json.Unmarshal(raw, &r))
			require.NotEmpty(t, r.Request)
			require.NotEmpty(t, r.Response)
			_, err = time.ParseDuration(r.Duration)
			require.NoError(t, err)
		})
	}
}

type factory func(socket.Tuple, socket.Port, common.Options) protocol.Decoder

var request = []byte("GET /health HTTP/1.1\r\nHost: test\r\n\r\n")
var dns = []byte("\x12\x34\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x04demo\x04test\x00\x00\x01\x00\x01")
var h2 = []byte{0, 0, 2, 1, 4, 0, 0, 0, 1, 0x82, 0x84, 0, 0, 1, 0, 1, 0, 0, 0, 1, 42}

func decode(newDecoder factory, data []byte) int {
	d := newDecoder(socket.Tuple{}, 0, common.NewOptions())
	defer d.Free()
	objs, _ := d.Decode(zerocopy.NewBuffer(data), time.Time{})
	return len(objs)
}

func fuzz(f *testing.F, newDecoder factory, seed []byte) {
	f.Add(seed)
	f.Add(seed[:len(seed)/2])
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 65535 {
			t.Skip()
		}
		decode(newDecoder, data)
	})
}
func FuzzHTTP(f *testing.F)  { fuzz(f, phttp.NewDecoder, request) }
func FuzzDNS(f *testing.F)   { fuzz(f, pdns.NewDecoder, dns) }
func FuzzHTTP2(f *testing.F) { fuzz(f, phttp2.NewDecoder, h2) }

func BenchmarkDecode(b *testing.B) {
	for _, tc := range []struct {
		name       string
		newDecoder factory
		data       []byte
	}{
		{"HTTP", phttp.NewDecoder, request},
		{"DNS", pdns.NewDecoder, dns},
		{"HTTP2", phttp2.NewDecoder, h2},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.data)))
			for i := 0; i < b.N; i++ {
				if decode(tc.newDecoder, tc.data) != 1 {
					b.Fatal("missing decoded message")
				}
			}
		})
	}
}

func TestDecoderStability(t *testing.T) {
	if os.Getenv("PACKETD_STRESS") != "1" {
		t.Skip("make test-stability")
	}
	snapshot := func() (int, int, uint64) {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		files, _ := os.ReadDir("/proc/self/fd")
		return runtime.NumGoroutine(), len(files), m.HeapAlloc
	}
	exercise := func() {
		for i := 0; i < 1000; i++ {
			if decode(phttp.NewDecoder, request) != 1 {
				t.Fatal("missing request")
			}
			decode(phttp2.NewDecoder, h2[:7])
			decode(pdns.NewDecoder, dns[:4])
		}
	}
	exercise()
	g, fd, heap := snapshot()
	duration, err := time.ParseDuration(os.Getenv("STRESS_TIME"))
	require.NoError(t, err)
	require.Positive(t, duration)
	end := time.Now().Add(duration)
	for time.Now().Before(end) {
		exercise()
	}
	g2, fd2, heap2 := snapshot()
	t.Logf("goroutines %d -> %d, FDs %d -> %d, heap %d -> %d", g, g2, fd, fd2, heap, heap2)
	require.LessOrEqual(t, g2, g+5)
	require.LessOrEqual(t, fd2, fd+5)
	require.LessOrEqual(t, heap2, heap+16<<20)
}
