package authsession

import (
	"crypto/sha256"

	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdpb"
)

// Digest is what a store keeps and looks up in place of the key it is handed.
//
// The key is a live credential: a table that holds it is one whose every copy
// -- a backup, a replica, a query somebody pasted -- signs its reader in. A
// [Store] writes the digest where it would have written the key, finds the row
// by the digest of the key it is asked about, and answers with the key it was
// given in [Session.Key], since the row does not have it.
//
// It is the SHA-256, 32 bytes, with no salt and nothing slow about it. What
// those defend is a secret somebody chose, and a key is 32 bytes of
// `crypto/rand`: there is no list of them to try.
//
// **Changing what a store digests with signs everybody out.** No row it kept
// is found by the new digest, and none can be made from the old, so a store
// that has one of its own already gains only that by moving to this.
func Digest(key string) []byte {
	sum := sha256.Sum256([]byte(key))

	return sum[:]
}

// MarshalGrant is a session's grant as a store keeps it, which [UnmarshalGrant]
// reads back: the wire form [auth.Introspection] gives a grant, so that a store
// need not know what a grant is made of.
//
// The grant that allows nothing is no bytes, and not nil: an empty value and
// not a NULL, for a column that takes none.
func MarshalGrant(g frame.Grant) ([]byte, error) {
	v, err := auth.Introspection(auth.Identity{Grant: g})
	if err != nil {
		return nil, err
	}

	return proto.Marshal(v.GetGrant())
}

// UnmarshalGrant reads a grant [MarshalGrant] wrote. No bytes are the grant
// that allows nothing, so a column that lost its value widens no session.
//
// An error is a row that does not read, and a [Store] answers it as one: it is
// neither [ErrNoSession] nor a session with some other grant.
func UnmarshalGrant(b []byte) (frame.Grant, error) {
	g := &pdpb.Grant{}
	if err := proto.Unmarshal(b, g); err != nil {
		return frame.Grant{}, err
	}
	v, err := auth.IdentityFrom(pdpb.TokenIntrospectResponse_builder{Grant: g}.Build())
	if err != nil {
		return frame.Grant{}, err
	}

	return v.Grant, nil
}
