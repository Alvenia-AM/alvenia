// SPDX-License-Identifier: EUPL-1.2

package web_test

import (
	"testing"

	"go.uber.org/goleak"
)

// TestMain fails the package when a test leaves a goroutine running: a page connection, a relay
// of live updates, a server.
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}
