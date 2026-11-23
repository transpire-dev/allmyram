package helper

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

func TestUnreachable(t *testing.T) {
	_, err := Client{Socket: filepath.Join(t.TempDir(), "absent.sock")}.Status(context.Background(), "r-0000000000000000")
	if err == nil {
		t.Fatal("status through a missing socket succeeded")
	}
	if !Unreachable(err) || !Unreachable(fmt.Errorf("start the probe job: %w", err)) {
		t.Errorf("a failed dial (%v) is not Unreachable", err)
	}
	if Unreachable(errors.New("helper: image refused")) || Unreachable(nil) {
		t.Error("an answer from the helper counts as Unreachable")
	}
}
