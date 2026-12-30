// Command benchcheck compares allocation medians from interleaved Go benchmark runs.
package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
)

type samples map[string][]float64

// Read the two integer metrics emitted by -benchmem. Timing and throughput
// fluctuate on shared runners and are left to benchstat.
func read(r io.Reader) (samples, error) {
	out := make(samples)
	scan := bufio.NewScanner(r)
	for scan.Scan() {
		line := scan.Text()
		if !strings.HasPrefix(line, "Benchmark") {
			continue
		}
		fields := strings.Fields(line)
		for _, unit := range []string{"B/op", "allocs/op"} {
			pos := slices.Index(fields, unit)
			if pos < 3 {
				return nil, fmt.Errorf("%s missing %s", fields[0], unit)
			}
			n, err := strconv.ParseUint(fields[pos-1], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("%s invalid %s: %w", fields[0], unit, err)
			}
			key := fields[0] + " " + unit
			out[key] = append(out[key], float64(n))
		}
	}
	if err := scan.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.New("no benchmark samples")
	}
	return out, nil
}

func median(values []float64) float64 {
	slices.Sort(values)
	n := len(values)
	return (values[(n-1)/2] + values[n/2]) / 2
}

func check(before, after io.Reader, count int) error {
	base, err := read(before)
	if err != nil {
		return fmt.Errorf("baseline: %w", err)
	}
	head, err := read(after)
	if err != nil {
		return fmt.Errorf("candidate: %w", err)
	}
	var failures []error
	for _, key := range slices.Sorted(maps.Keys(base)) {
		a, b := base[key], head[key]
		switch {
		case len(b) == 0:
			failures = append(failures, fmt.Errorf("missing %s", key))
		case len(a) != count || len(b) != count:
			failures = append(failures, fmt.Errorf("%s expected %d samples, got %d and %d", key, count, len(a), len(b)))
		default:
			prev, cur := median(a), median(b)
			if cur*100 > prev*110 {
				failures = append(failures, fmt.Errorf("%s median %.1f -> %.1f exceeds 10%% budget", key, prev, cur))
			}
		}
		delete(head, key)
	}
	for _, key := range slices.Sorted(maps.Keys(head)) {
		failures = append(failures, fmt.Errorf("unexpected %s", key))
	}
	return errors.Join(failures...)
}

func run(count int, paths []string) error {
	if count < 1 || len(paths) != 2 {
		return errors.New("usage: benchcheck -count N before.txt after.txt")
	}
	before, err := os.ReadFile(paths[0])
	if err != nil {
		return err
	}
	after, err := os.ReadFile(paths[1])
	if err != nil {
		return err
	}
	return check(bytes.NewReader(before), bytes.NewReader(after), count)
}

func main() {
	count := flag.Int("count", 10, "expected samples per benchmark and revision")
	flag.Parse()
	if err := run(*count, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("Allocation medians are within 10%% of baseline (%d samples per revision).\n", *count)
}
