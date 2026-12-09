package searchopensearch

import (
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// maxFile is the most read of a file [Config.PasswordFile] or [Config.CAFile]
// names: what the configuration reads of a file into a `ref.String`, 1 MiB --
// room for a system's whole CA bundle.
const maxFile = 1 << 20

// readFiles is `c` with the password and the CA its files hold, read now.
//
// The adapter reads them, and not the configuration, because the
// configuration reads a `${file:}` only into a field declared for one -- a
// `ref.String`, which reads it again when it changes -- and `search.options`
// is a map: a `${file:}` there is refused as the process starts. What is read
// is read as a `ref.String` reads it, so a file means here what it means to
// every other field of the configuration.
func (c Config) readFiles() (Config, error) {
	if c.Password != "" && c.PasswordFile != "" {
		return c, errors.New("password and password_file: both are said; say the password one way")
	}
	if c.CA != "" && c.CAFile != "" {
		return c, errors.New("ca and ca_file: both are said; say the CA one way")
	}
	if c.PasswordFile != "" {
		if c.Username == "" {
			return c, errors.New("password_file: is set and username is not; a password signs in as somebody")
		}
		v, err := readFile("password_file", c.PasswordFile)
		if err != nil {
			return c, err
		}
		c.Password = v
	}
	if c.CAFile != "" {
		v, err := readFile("ca_file", c.CAFile)
		if err != nil {
			return c, err
		}
		if !x509.NewCertPool().AppendCertsFromPEM([]byte(v)) {
			return c, fmt.Errorf("ca_file: %s holds no PEM certificate", c.CAFile)
		}
		c.CA = v
	}
	return c, nil
}

// readFile is the content of the file at `path`, which option `name` names,
// as `ref.StringDecoder` reads one (github.com/lesomnus/xli/cfg/ref): a
// regular file of at most [maxFile] bytes, without one trailing "\n" or
// "\r\n" and nothing else trimmed, and not empty. An error names the option
// and the path and nothing the file holds.
func readFile(name, path string) (string, error) {
	// Looked at before it is opened: opening a FIFO blocks, and a device
	// may never end.
	fi, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s: %s is not a regular file", name, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return "", fmt.Errorf("%s: read %s: %w", name, path, err)
	}
	if len(b) > maxFile {
		return "", fmt.Errorf("%s: %s is over the %d bytes read of it", name, path, maxFile)
	}
	s := string(b)
	if v, ok := strings.CutSuffix(s, "\r\n"); ok {
		s = v
	} else {
		s = strings.TrimSuffix(s, "\n")
	}
	if s == "" {
		return "", fmt.Errorf("%s: %s holds nothing", name, path)
	}
	return s, nil
}
