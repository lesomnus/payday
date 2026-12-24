package asset

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/access"
)

// TestTheAccessRecordRefusesTheFileMethods: the record knows the file methods
// by name and not by this package, so a rename here is held to it here.
func TestTheAccessRecordRefusesTheFileMethods(t *testing.T) {
	for _, method := range []string{MethodUpload, MethodDownload} {
		c := access.Config{Downloads: []string{method}, Writer: &access.Writer{}}
		require.Panics(t, func() { c.Interceptor() }, method)
	}
}
