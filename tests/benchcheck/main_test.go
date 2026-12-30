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
		{"invalid time", strings.ReplaceAll(base+base, "125", "NaN"), "ns/op"},
		{"infinite time", strings.ReplaceAll(base+base, "125", "+Inf"), "ns/op"},
		{"missing time", strings.ReplaceAll(base+base, "125 ns/op", ""), "ns/op"},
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

func TestPairedTimeBudget(t *testing.T) {
	const steady = "BenchmarkOneWay 10 100.0 ns/op 469 B/op 10 allocs/op\n"
	slow := strings.Replace(steady, "100.0", "378", 1)
	limit := strings.Replace(steady, "100.0", "130", 1)
	base := strings.Repeat(steady, 10)
	compare := func(a, b string) error {
		return check(strings.NewReader(a), strings.NewReader(b), 10)
	}
	require.NoError(t, compare(base, strings.Repeat(limit, 10)))
	require.NoError(t, compare(base, slow+strings.Repeat(steady, 9)))
	require.NoError(t, compare(base, strings.Repeat(slow, 7)+strings.Repeat(steady, 3)))
	require.ErrorContains(t, compare(base, strings.Repeat(slow, 8)+steady+steady), "8/10")
	require.ErrorContains(t, compare(base, strings.Repeat(slow, 10)), "ns/op")
	// Sorting before pairing would wrongly mark eight of these rounds slow.
	fast := strings.Replace(steady, "100.0", "50", 1)
	a := strings.Repeat(fast, 3) + strings.Repeat(steady, 7)
	b := strings.Repeat(slow, 7) + strings.Repeat(steady, 3)
	require.NoError(t, compare(a, b))
}

func TestMedianIgnoresOneOutlier(t *testing.T) {
	const steady = "BenchmarkDecodeHTTP2/Indexed 100 500 ns/op 900 B/op 30 allocs/op\n"
	const high = "BenchmarkDecodeHTTP2/Indexed 100 500 ns/op 2000 B/op 80 allocs/op\n"
	require.NoError(t, check(strings.NewReader(steady+steady+steady), strings.NewReader(high+steady+steady), 3))
}
