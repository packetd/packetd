package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCheck(t *testing.T) {
	const (
		base   = "BenchmarkRoundTrip/HTTP2 900 125 ns/op 300 MB/s 1000 B/op 50 allocs/op\n"
		slow   = "BenchmarkRoundTrip/HTTP2 10 9900 ns/op 10 MB/s 1100 B/op 55 allocs/op\n"
		memory = "BenchmarkRoundTrip/HTTP2 900 120 ns/op 1001 MB/s 1101 B/op 50 allocs/op\n"
		alloc  = "BenchmarkRoundTrip/HTTP2 900 110 ns/op 1 calls/op 1000 B/op 56 allocs/op\n"
	)
	for _, tc := range []struct {
		name, after, failure string
	}{
		{"inclusive limit and slower time", slow + slow, ""},
		{"even median", alloc + base, ""},
		{"bytes", memory + memory, "B/op"},
		{"allocations", alloc + alloc, "allocs/op"},
		{"short run", base, "samples"},
		{"different workloads", strings.ReplaceAll(base+base, "HTTP2", "GRPC"), "missing"},
		{"extra workload", base + base + strings.ReplaceAll(base+base, "HTTP2", "GRPC"), "unexpected"},
		{"truncated metrics", base + "BenchmarkRoundTrip/HTTP2 30 115 ns/op\n", "B/op"},
		{"invalid metric", strings.ReplaceAll(base+base, "1000", "NaN"), "B/op"},
		{"empty", "PASS\n", "no benchmark"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := check(strings.NewReader("goos: linux\n"+base+base+"PASS\n"), strings.NewReader(tc.after), 2)
			if tc.failure == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.failure)
			}
		})
	}
}

func TestMedianIgnoresOneOutlier(t *testing.T) {
	const steady = "BenchmarkDecodeHTTP2/Indexed 100 500 ns/op 900 B/op 30 allocs/op\n"
	const high = "BenchmarkDecodeHTTP2/Indexed 100 500 ns/op 2000 B/op 80 allocs/op\n"
	require.NoError(t, check(strings.NewReader(steady+steady+steady), strings.NewReader(high+steady+steady), 3))
}
