package web

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// Inside the package because what is held here is how the body is read, read
// by read, and through the listener connect-go decides the reads.

// pieces is a reader that gives at most `n` bytes a read, and counts what was
// read of it.
type pieces struct {
	r    io.Reader
	n    int
	read int
}

func (p *pieces) Read(b []byte) (int, error) {
	if len(b) > p.n {
		b = b[:p.n]
	}
	n, err := p.r.Read(b)
	p.read += n

	return n, err
}

func (*pieces) Close() error { return nil }

// readIn is everything read off `r` in reads of at most `n` bytes, and the
// error that ended it; io.EOF is no error.
func readIn(r io.Reader, n int) ([]byte, error) {
	var got []byte
	b := make([]byte, n)
	for {
		k, err := r.Read(b)
		got = append(got, b[:k]...)
		if errors.Is(err, io.EOF) {
			return got, nil
		}
		if err != nil {
			return got, err
		}
	}
}

func envelope(flags byte, size int, b byte) []byte {
	e := make([]byte, 5, 5+size)
	e[0] = flags
	binary.BigEndian.PutUint32(e[1:], uint32(size))

	return append(e, bytes.Repeat([]byte{b}, size)...)
}

// TestTheEnvelopesAreFollowedWhereverTheReadsFall: what is let through is
// every envelope up to and including the prefix of the first message larger
// than the limit, and not a byte after it -- however the body arrives and
// however it is asked for: a byte at a time, a prefix split across reads,
// several messages in one read; with a message of no length, one of exactly
// the limit followed by another, and Connect's end-of-stream frame among them.
func TestTheEnvelopesAreFollowedWhereverTheReadsFall(t *testing.T) {
	const limit = 16

	var taken []byte
	for _, e := range [][]byte{
		envelope(0, 3, 'a'),
		envelope(0, 0, 0),
		envelope(0, limit, 'b'),
		envelope(0, 1, 'c'),
		envelope(0b10, 2, 'd'),
	} {
		taken = append(taken, e...)
	}
	over := envelope(0, limit+1, 'x')[:5]
	after := bytes.Repeat([]byte{'x'}, 4<<10)

	for _, arrives := range []int{1, 2, 3, 4, 5, 6, 7, limit + 5, 1 << 20} {
		for _, asked := range []int{1, 3, 5, 512, 1 << 20} {
			t.Run(fmt.Sprintf("arriving %d asked %d", arrives, asked), func(t *testing.T) {
				t.Run("all taken", func(t *testing.T) {
					x := require.New(t)

					body := &pieces{r: bytes.NewReader(taken), n: arrives}
					got, err := readIn(&envelopes{r: body, limit: limit}, asked)
					x.NoError(err)
					x.Equal(taken, got)
				})

				t.Run("one too large", func(t *testing.T) {
					x := require.New(t)

					body := &pieces{r: io.MultiReader(bytes.NewReader(taken), bytes.NewReader(over), bytes.NewReader(after)), n: arrives}
					e := &envelopes{r: body, limit: limit}
					got, err := readIn(e, asked)

					var tooLarge *http.MaxBytesError
					x.ErrorAs(err, &tooLarge)
					x.EqualValues(limit, tooLarge.Limit)
					x.Equal(append(append([]byte{}, taken...), over...), got)
					x.Equal(len(taken)+len(over), body.read, "read past the prefix")

					n, err := e.Read(make([]byte, 64))
					x.Zero(n)
					x.ErrorAs(err, &tooLarge, "the end is not where it stays")
					x.Equal(len(taken)+len(over), body.read)
				})
			})
		}
	}

	t.Run("the first message too large", func(t *testing.T) {
		x := require.New(t)

		body := &pieces{r: io.MultiReader(bytes.NewReader(over), bytes.NewReader(after)), n: 1 << 20}
		got, err := readIn(&envelopes{r: body, limit: limit}, 1<<20)

		var tooLarge *http.MaxBytesError
		x.ErrorAs(err, &tooLarge)
		x.Equal(over, got)
		x.Equal(len(over), body.read)
	})

	t.Run("a body that ends inside a prefix", func(t *testing.T) {
		x := require.New(t)

		cut := append(append([]byte{}, taken...), over[:3]...)
		got, err := readIn(&envelopes{r: &pieces{r: bytes.NewReader(cut), n: 2}, limit: limit}, 512)
		x.NoError(err, "connect-go is the one to say a prefix is incomplete")
		x.Equal(cut, got)
	})
}

// TestABodyOfOneMessageIsReadToTheLimitAndNoFurther: a Connect unary body is
// let through up to the limit, a body of exactly the limit is taken, and one
// byte more is the end of it -- and a body that declares a larger length is
// refused at the first read with nothing read.
func TestABodyOfOneMessageIsReadToTheLimitAndNoFurther(t *testing.T) {
	const limit = 16

	for _, arrives := range []int{1, 3, limit, limit + 1, 1 << 20} {
		for _, asked := range []int{1, 3, limit, limit + 1, 512} {
			t.Run(fmt.Sprintf("arriving %d asked %d", arrives, asked), func(t *testing.T) {
				t.Run("the limit", func(t *testing.T) {
					x := require.New(t)

					b := bytes.Repeat([]byte{'a'}, limit)
					for _, length := range []int64{limit, -1} {
						got, err := readIn(whole(&pieces{r: bytes.NewReader(b), n: arrives}, length, limit), asked)
						x.NoError(err)
						x.Equal(b, got)
					}
				})

				t.Run("more", func(t *testing.T) {
					x := require.New(t)

					body := &pieces{r: bytes.NewReader(bytes.Repeat([]byte{'a'}, 4<<10)), n: arrives}
					o := whole(body, -1, limit)
					got, err := readIn(o, asked)

					var tooLarge *http.MaxBytesError
					x.ErrorAs(err, &tooLarge)
					x.EqualValues(limit, tooLarge.Limit)
					x.Len(got, limit)
					x.LessOrEqual(body.read, limit+1, "read past the limit")

					read := body.read
					_, err = o.Read(make([]byte, 64))
					x.ErrorAs(err, &tooLarge, "the end is not where it stays")
					x.Equal(read, body.read)
				})
			})
		}
	}

	t.Run("a declared length larger than the limit", func(t *testing.T) {
		x := require.New(t)

		body := &pieces{r: bytes.NewReader(bytes.Repeat([]byte{'a'}, limit+1)), n: 1 << 20}
		n, err := whole(body, limit+1, limit).Read(make([]byte, 64))

		var tooLarge *http.MaxBytesError
		x.ErrorAs(err, &tooLarge)
		x.Zero(n)
		x.Zero(body.read, "read a body that said it was too large")
	})
}

// TestTheFramingIsTheOneConnectGoChooses: the content types connect-go answers
// in envelopes are read as envelopes, whatever their case and parameters, and
// every other is one message.
func TestTheFramingIsTheOneConnectGoChooses(t *testing.T) {
	for ct, want := range map[string]bool{
		"application/connect+json":                true,
		"application/connect+proto":               true,
		"application/grpc":                        true,
		"application/grpc+proto":                  true,
		"application/grpc+json":                   true,
		"application/grpc-web":                    true,
		"application/grpc-web+proto":              true,
		"application/grpc-web+json":               true,
		"Application/GRPC-Web+Proto":              true,
		"application/connect+json; charset=utf-8": true,
		"application/json":                        false,
		"application/proto":                       false,
		"application/json; charset=utf-8":         false,
		"Application/JSON":                        false,
		"":                                        false,
	} {
		require.Equal(t, want, enveloped(ct), "%q", ct)
	}
}
