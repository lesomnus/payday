//go:build !unix

package secretfile

// oNoFollow is nothing where there is no such flag; what was opened is still
// checked to be a regular file.
const oNoFollow = 0
