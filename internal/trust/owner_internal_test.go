// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package trust

import "testing"

// This test needs the unexported newOwner, so it lives in package trust,
// which cannot use trusttest (trusttest imports trust).

func TestOwnerRejectsBadAgentSignature(t *testing.T) {
	owner := ed25519Signer(t).PublicKey()
	liar := ed25519Signer(t) // signs fine, but not as owner
	o := newOwner(owner, liar, nil)
	if _, err := o.Signer().Sign(nil, []byte("data")); err == nil {
		t.Fatal("a signature that does not verify under the owner key was accepted")
	}
}
