//go:build !windows

package api

import (
	"errors"
	"testing"
)

func makeDirJunction(t *testing.T, _, _ string) error {
	t.Helper()
	return errors.New("directory junctions exist only on Windows")
}
