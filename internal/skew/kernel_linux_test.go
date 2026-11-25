package skew

import "testing"

// The read changes nothing and needs no privilege, so it works in any test.
func TestKernelSyncedReads(t *testing.T) {
	if _, err := KernelSynced(); err != nil {
		t.Fatalf("KernelSynced: %v", err)
	}
}
