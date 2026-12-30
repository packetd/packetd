package integration

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

type exchange struct {
	protocol          string
	port              int
	request, response []byte
}

func headerBlock(t *testing.T, fields ...string) []byte {
	t.Helper()
	var block bytes.Buffer
	enc := hpack.NewEncoder(&block)
	for i := 0; i < len(fields); i += 2 {
		require.NoError(t, enc.WriteField(hpack.HeaderField{Name: fields[i], Value: fields[i+1]}))
	}
	return block.Bytes()
}

func headersOnly(t *testing.T, fields ...string) []byte {
	t.Helper()
	var wire bytes.Buffer
	f := http2.NewFramer(&wire, nil)
	require.NoError(t, f.WriteHeaders(http2.HeadersFrameParam{StreamID: 1, EndHeaders: true, EndStream: true, BlockFragment: headerBlock(t, fields...)}))
	return wire.Bytes()
}

func grpcFrames(t *testing.T, response bool) []byte {
	t.Helper()
	fields := []string{":method", "POST", ":scheme", "http", ":authority", "demo.test", ":path", "/demo.Health/Check", "te", "trailers"}
	if response {
		fields = []string{":status", "200"}
	}
	block := headerBlock(t, append(fields, "content-type", "application/grpc")...)
	var wire bytes.Buffer
	f := http2.NewFramer(&wire, nil)
	require.NoError(t, f.WriteHeaders(http2.HeadersFrameParam{StreamID: 1, EndHeaders: true, BlockFragment: block}))
	require.NoError(t, f.WriteData(1, !response, []byte{0, 0, 0, 0, 0}))
	if response {
		// HTTP 200 with a non-zero RPC status makes a lost trailer observable.
		trailer := headerBlock(t, "grpc-status", "7", "grpc-message", "denied")
		require.NoError(t, f.WriteHeaders(http2.HeadersFrameParam{StreamID: 1, EndStream: true, BlockFragment: trailer[:3]}))
		require.NoError(t, f.WriteContinuation(1, true, trailer[3:]))
	}
	return wire.Bytes()
}

func examples(t *testing.T) []exchange {
	query := []byte("\x12\x34\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x04demo\x04test\x00\x00\x01\x00\x01")
	answer := bytes.Clone(query)
	answer[2] = 0x81
	answer[3] = 0x83
	return []exchange{
		{"http", 18080, []byte("GET /probe HTTP/1.1\r\nHost: demo.test\r\nTraceparent: 00-0123456789abcdef0123456789abcdef-0123456789abcdef-01\r\n\r\n"), []byte("HTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\npong")},
		{"redis", 16379, []byte("*2\r\n$3\r\nGET\r\n$3\r\nkey\r\n"), []byte("$4\r\npong\r\n")},
		{"dns", 10053, query, answer},
		{"http2", 18082, headersOnly(t, ":method", "GET", ":scheme", "http", ":authority", "demo.test", ":path", "/health"), headersOnly(t, ":status", "204")},
		{"grpc", 15051, grpcFrames(t, false), grpcFrames(t, true)},
	}
}

// Build a small Ethernet capture from reviewable synthetic traffic, never from a user's network.
func capture(t *testing.T, cases []exchange) string {
	path := filepath.Join(t.TempDir(), "traffic.pcap")
	file, err := os.Create(path)
	require.NoError(t, err)
	w := pcapgo.NewWriter(file)
	require.NoError(t, w.WriteFileHeader(65535, layers.LinkTypeEthernet))
	at := time.Unix(1700000000, 0)
	write := func(src, dst int, data []byte, udp bool, seq uint32) {
		a, b := net.IPv4(192, 0, 2, 1), net.IPv4(192, 0, 2, 2)
		if src < 30000 {
			a, b = b, a
		}
		eth := &layers.Ethernet{SrcMAC: net.HardwareAddr{2, 0, 0, 0, 0, 1}, DstMAC: net.HardwareAddr{2, 0, 0, 0, 0, 2}, EthernetType: layers.EthernetTypeIPv4}
		ip := &layers.IPv4{Version: 4, TTL: 64, SrcIP: a, DstIP: b, Protocol: layers.IPProtocolTCP}
		var l4 gopacket.SerializableLayer
		if udp {
			ip.Protocol = layers.IPProtocolUDP
			u := &layers.UDP{SrcPort: layers.UDPPort(src), DstPort: layers.UDPPort(dst)}
			require.NoError(t, u.SetNetworkLayerForChecksum(ip))
			l4 = u
		} else {
			tcp := &layers.TCP{SrcPort: layers.TCPPort(src), DstPort: layers.TCPPort(dst), Seq: seq, ACK: true, PSH: true, Window: 4096}
			require.NoError(t, tcp.SetNetworkLayerForChecksum(ip))
			l4 = tcp
		}
		buf := gopacket.NewSerializeBuffer()
		require.NoError(t, gopacket.SerializeLayers(buf, gopacket.SerializeOptions{ComputeChecksums: true, FixLengths: true}, eth, ip, l4, gopacket.Payload(data)))
		n := len(buf.Bytes())
		require.NoError(t, w.WritePacket(gopacket.CaptureInfo{Timestamp: at, CaptureLength: n, Length: n}, buf.Bytes()))
		at = at.Add(time.Millisecond)
	}
	// Split the nine-byte frame header, HPACK fields and trailing CONTINUATION.
	writeFragments := func(src, dst int, data []byte) {
		for i := 0; i < len(data); i += 5 {
			write(src, dst, data[i:min(i+5, len(data))], false, uint32(i+1))
		}
	}
	for i, c := range cases {
		client := 31000 + i
		udp := c.protocol == "dns"
		if c.protocol == "http2" || c.protocol == "grpc" {
			writeFragments(client, c.port, c.request)
			writeFragments(c.port, client, c.response)
			continue
		}
		if c.protocol == "http" {
			write(client, c.port, c.request[:21], false, 1)
			write(client, c.port, c.request[21:], false, 22)
		} else {
			write(client, c.port, c.request, udp, 1)
		}
		write(c.port, client, c.response, udp, 1)
	}
	// A truncated request and malformed datagram must not generate additional calls.
	write(33000, 18080, []byte("GET /unfinished"), false, 1)
	write(33001, 10053, []byte{0, 1, 2}, true, 1)
	require.NoError(t, file.Close())
	return path
}
