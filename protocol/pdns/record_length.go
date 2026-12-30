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
	"encoding/binary"
	"net"

	"golang.org/x/net/dns/dnsmessage"
)

// dnsmessage 的部分类型按字段内容读取，再按声明的 RDLENGTH 前进。
// 只核对线上的字节边界，名称解压和记录解码仍交给 dnsmessage。
func validatedRecordCount(msg []byte) (int, bool) {
	if len(msg) < 12 {
		return 0, false
	}
	u16 := binary.BigEndian.Uint16
	records := int(u16(msg[6:])) + int(u16(msg[8:])) + int(u16(msg[10:]))
	if records == 0 {
		return records, true
	}
	b := msg[12:]
	for range int(u16(msg[4:])) {
		n := wireNameLen(b)
		if n < 0 || len(b) < n+4 {
			return 0, false
		}
		b = b[n+4:] // QTYPE, QCLASS
	}
	for range records {
		n := wireNameLen(b)
		if n < 0 || len(b) < n+10 {
			return 0, false
		}
		kind := dnsmessage.Type(u16(b[n:]))
		size := int(u16(b[n+8:]))
		b = b[n+10:]
		if len(b) < size || !validRData(kind, b[:size]) {
			return 0, false
		}
		b = b[size:]
	}
	return records, true
}

// 压缩指针在当前记录中只占两个字节，无需跟随指针。
func wireNameLen(b []byte) int {
	for i := 0; i < len(b); {
		n := int(b[i])
		switch {
		case n == 0:
			return i + 1
		case n >= 0xc0 && i+1 < len(b):
			return i + 2
		case n > 63:
			return -1
		}
		i += n + 1
	}
	return -1
}

func validRData(kind dnsmessage.Type, b []byte) bool {
	switch kind {
	case dnsmessage.TypeA:
		return len(b) == net.IPv4len
	case dnsmessage.TypeAAAA:
		return len(b) == net.IPv6len
	case dnsmessage.TypeNS, dnsmessage.TypeCNAME, dnsmessage.TypePTR:
		return wireNameLen(b) == len(b)
	case dnsmessage.TypeMX:
		return len(b) >= 2 && wireNameLen(b[2:]) == len(b)-2
	case dnsmessage.TypeSRV:
		return len(b) >= 6 && wireNameLen(b[6:]) == len(b)-6
	case dnsmessage.TypeSOA:
		// MNAME、RNAME 和五个 32 位整数。
		n := wireNameLen(b)
		return n >= 0 && len(b) >= n+20 && wireNameLen(b[n:]) == len(b)-n-20
	case dnsmessage.TypeOPT:
		for len(b) > 0 {
			if len(b) < 4 {
				return false
			}
			n := 4 + int(binary.BigEndian.Uint16(b[2:]))
			if n > len(b) {
				return false
			}
			b = b[n:]
		}
	}
	return true
}
