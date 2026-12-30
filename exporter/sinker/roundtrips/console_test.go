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

package roundtrips

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/exporter"
)

func TestConsoleClosePreservesCallerStdout(t *testing.T) {
	r, w, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, r.Close())
		require.NoError(t, w.Close())
	})
	previous := os.Stdout
	os.Stdout = w
	sink, err := New(exporter.Config{RoundTrips: exporter.RoundTripsConfig{Console: true}})
	os.Stdout = previous
	require.NoError(t, err)
	sink.Close()
	_, err = w.WriteString("still writable")
	require.NoError(t, err)
}
