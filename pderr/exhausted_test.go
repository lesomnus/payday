package pderr_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestNoResourceExhaustedWithoutAReason: the code means "wait", or "you fell
// behind", or "too large", and a client does a different thing about each. So
// nothing here refuses with it but through a reason, which says which.
//
// Read off the source, what the generator and `pd new` write included, because
// the refusals are in a dozen packages and the next one is in none of them yet.
func TestNoResourceExhaustedWithoutAReason(t *testing.T) {
	x := require.New(t)

	bare := regexp.MustCompile(`status\.(Error|Errorf|New|Newf)\(\s*codes\.ResourceExhausted\b`)
	x.True(bare.MatchString("status.Errorf(\n\tcodes.ResourceExhausted, `no`)"))

	files := 0
	var found []string
	x.NoError(filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if slices.Contains([]string{"node_modules", ".git"}, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		source := strings.HasSuffix(path, ".go") || strings.HasSuffix(path, ".go.tmpl")
		if !source || strings.HasSuffix(strings.TrimSuffix(path, ".tmpl"), "_test.go") {
			return nil
		}

		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files++
		if bare.Match(b) {
			found = append(found, path)
		}

		return nil
	}))
	x.Greater(files, 100)
	x.Empty(found, "refuses ResourceExhausted and does not say why: pderr.Refusef")
}
