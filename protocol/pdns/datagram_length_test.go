// Copyright 2025 The packetd Authors
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package pdns

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/dns/dnsmessage"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/internal/zerocopy"
)

func TestDatagramRecordLength(t *testing.T) {
	d := NewDecoder(socket.Tuple{}, 53, nil)
	defer d.Free()
	for _, tc := range []struct {
		kind dnsmessage.Type
		data []byte
	}{
		{dnsmessage.TypeA, []byte{192, 0, 2, 1}},
		{dnsmessage.TypeAAAA, make([]byte, 16)},
		{dnsmessage.TypeOPT, []byte{0, 12, 0, 1, 0}},
		{dnsmessage.TypeNS, []byte{0xc0, 12}},
		{dnsmessage.TypeCNAME, []byte{0xc0, 12}},
		{dnsmessage.TypePTR, []byte{0xc0, 12}},
		{dnsmessage.TypeMX, []byte{0, 1, 0xc0, 12}},
		{dnsmessage.TypeSRV, []byte{0, 0, 0, 1, 0, 80, 1, 'x', 0}},
		{dnsmessage.TypeSOA, append([]byte{0xc0, 12, 0xc0, 12}, make([]byte, 20)...)},
	} {
		for _, count := range []int{7, 9, 11} { // ANCOUNT, NSCOUNT, ARCOUNT
			msg := buildQuestionMessage(t, dnsmessage.Question{Name: dnsmessage.MustNewName("example.test."), Type: tc.kind, Class: dnsmessage.ClassINET})
			require.GreaterOrEqual(t, len(msg), 12)
			msg[2], msg[count] = 0x80, 1
			// Owner references the first question. Only vary the declared RDLENGTH.
			msg = append(msg, 0xc0, 12, 0, byte(tc.kind), 0, 1, 0, 0, 0, 1, 0, 0)
			pos := len(msg) - 1
			msg = append(msg, tc.data...)
			for _, delta := range []int{-1, 1, 0} {
				msg[pos] = byte(len(tc.data) + delta)
				rows, err := d.Decode(zerocopy.NewBuffer(msg), time.Time{})
				if delta != 0 {
					if err == nil || len(rows) != 0 {
						t.Errorf("type=%v count=%d declared=%d actual=%d rows=%d err=%v", tc.kind, count, msg[pos], len(tc.data), len(rows), err)
					}
					continue
				}
				require.NoError(t, err)
				require.Len(t, rows, 1)
				require.Equal(t, len(msg), rows[0].Obj.(*Response).Size)
			}
		}
	}
}

func TestQuestionOnlyAfterAdditionalRecords(t *testing.T) {
	d := NewDecoder(socket.Tuple{}, 53, nil)
	defer d.Free()

	query := buildQuestionMessage(t, dnsmessage.Question{
		Name: dnsmessage.MustNewName("demo.test."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET,
	})
	// ARCOUNT=1, with a compressed owner pointing at demo.test.
	extra := append(append([]byte(nil), query...), 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 5, 0, 4, 192, 0, 2, 1)
	extra[11] = 1
	read := func(data []byte) Message {
		t.Helper()
		rows, err := d.Decode(zerocopy.NewBuffer(data), time.Time{})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		return rows[0].Obj.(*Request).Message
	}

	first := read(extra)
	require.Len(t, first.AdditionalSec, 1)
	plain := read(query)
	require.Equal(t, "demo.test.", plain.QuestionSec.Name)
	require.Empty(t, plain.AdditionalSec)
	require.Equal(t, "192.0.2.1", first.AdditionalSec[0].Record)

	// No resource records does not imply that every question is complete.
	truncated := append([]byte(nil), query...)
	truncated[5] = 2
	rows, err := d.Decode(zerocopy.NewBuffer(truncated), time.Time{})
	require.Error(t, err)
	require.Empty(t, rows)
	require.Equal(t, plain, read(query))
}
