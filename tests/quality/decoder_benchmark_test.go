package quality

import (
	"encoding/binary"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/internal/zerocopy"
	"github.com/packetd/packetd/protocol/pamqp"
	"github.com/packetd/packetd/protocol/pdns"
	"github.com/packetd/packetd/protocol/phttp"
	"github.com/packetd/packetd/protocol/pkafka"
	"github.com/packetd/packetd/protocol/pmongodb"
	"github.com/packetd/packetd/protocol/pmysql"
	"github.com/packetd/packetd/protocol/ppostgresql"
	"github.com/packetd/packetd/protocol/predis"
	"github.com/packetd/packetd/protocol/role"
)

var benchTuple = socket.Tuple{SrcPort: 53124, DstPort: 8080}

type sample struct {
	name       string
	newDecoder factory
	wire       []byte
}

func requestSamples(tb testing.TB) []sample {
	tb.Helper()
	sql := []byte("SELECT * FROM users WHERE id = 1;")
	mysql := append([]byte{byte(len(sql) + 1), 0, 0, 0, 3}, sql...)
	postgres := append(append([]byte{'Q', 0, 0, 0, byte(len(sql) + 5)}, sql...), 0)
	doc, err := bson.Marshal(bson.D{
		{Key: "find", Value: "users"},
		{Key: "filter", Value: bson.D{{Key: "id", Value: 1}}},
		{Key: "$db", Value: "bench"},
	})
	if err != nil {
		tb.Fatal(err)
	}
	// OP_MSG with one body section.
	mongo := append(make([]byte, 21), doc...)
	binary.LittleEndian.PutUint32(mongo, uint32(len(mongo)))
	binary.LittleEndian.PutUint32(mongo[4:], 1)
	binary.LittleEndian.PutUint32(mongo[12:], 2013)
	return []sample{
		{"HTTP", phttp.NewDecoder, []byte("GET /users/1 HTTP/1.1\r\nHost: example.test\r\nUser-Agent: demo/1.0\r\nAccept: application/json\r\nX-Region: east\r\n\r\n")},
		{"DNS", pdns.NewDecoder, dns},
		{"Redis", predis.NewDecoder, []byte("*2\r\n$3\r\nGET\r\n$6\r\nuser:1\r\n")},
		{"MySQL", pmysql.NewDecoder, mysql},
		{"PostgreSQL", ppostgresql.NewDecoder, postgres},
		{"MongoDB", pmongodb.NewDecoder, mongo},
		// Metadata request and channel.open, respectively.
		{"Kafka", pkafka.NewDecoder, []byte("\x00\x00\x00\x1b\x00\x03\x00\x00\x00\x00\x00\x01\x00\x06client\x00\x00\x00\x01\x00\x05topic")},
		{"AMQP", pamqp.NewDecoder, []byte{1, 0, 1, 0, 0, 0, 5, 0, 20, 0, 10, 0, 0xce}},
	}
}

// Verify the payload was parsed, not just framed. Avoid adding reflection or
// formatting to the timed loop.
func validRequest(obj any) bool {
	switch v := obj.(type) {
	case *phttp.Request:
		return v.Method == "GET" && v.Path == "/users/1"
	case *pdns.Request:
		return v.Message.Header.ID == 0x1234 && v.Message.QuestionSec.Name == "demo.test."
	case *predis.Request:
		return v.Command == "GET"
	case *pmysql.Request:
		return v.Command == "QUERY" && v.Statement == "SELECT * FROM users WHERE id = 1;"
	case *ppostgresql.Request:
		q, ok := v.Packet.(*ppostgresql.QueryPacket)
		return ok && q.Statement == "SELECT * FROM users WHERE id = 1;"
	case *pmongodb.Request:
		return v.CmdName == "find" && v.Collection == "users"
	case *pkafka.Request:
		return v.Packet != nil && v.Packet.API == "Metadata" && v.Packet.Topic == "topic"
	case *pamqp.Request:
		return v.ClassMethod != nil && v.ClassMethod.Class == "Channel" && v.ClassMethod.Method == "Open"
	default:
		return false
	}
}

// Keep the same decoder and input buffer across requests. BenchmarkDecode covers cold starts.
func BenchmarkDecodeSteady(b *testing.B) {
	for _, tc := range requestSamples(b) {
		b.Run(tc.name, func(b *testing.B) {
			d := tc.newDecoder(benchTuple, 8080, common.NewOptions())
			defer d.Free()
			r := zerocopy.NewBuffer(nil)
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.wire)))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				r.Write(tc.wire)
				out, err := d.Decode(r, time.Time{})
				if err != nil || len(out) != 1 || out[0].Role != role.Request {
					b.Fatalf("iteration %d returned %d objects, error %v", i, len(out), err)
				}
				if !validRequest(out[0].Obj) {
					b.Fatalf("incomplete request at iteration %d", i)
				}
			}
			b.StopTimer()
		})
	}
}
