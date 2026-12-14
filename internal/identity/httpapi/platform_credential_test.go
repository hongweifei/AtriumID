package httpapi

import (
	"testing"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

func TestCredentialUserIDTargetVersusOwner(t *testing.T) {
	ownerID := uuid.New()
	owner := &store.User{ID: ownerID}
	identity := &store.PlatformIdentity{ID: uuid.New()}
	if got := credentialUserID(identity, owner); got != ownerID {
		t.Fatalf("credential user id = %s, want %s", got, ownerID)
	}
	if got := credentialUserID(nil, owner); got != uuid.Nil {
		t.Fatalf("standalone account has a credential owner id: %s", got)
	}
	if got := credentialUserID(identity, nil); got != uuid.Nil {
		t.Fatalf("missing owner has a credential owner id: %s", got)
	}
	if !sharedCredential(&store.User{ID: uuid.New()}, owner) {
		t.Fatal("different account not reported as sharing a credential")
	}
	if sharedCredential(owner, owner) {
		t.Fatal("same account reported as sharing a credential")
	}
	if sharedCredential(owner, nil) {
		t.Fatal("missing owner reported as sharing a credential")
	}
}

func TestLoginCredentialDetailKeepsActorDetail(t *testing.T) {
	ownerID := uuid.New()
	detail := loginCredentialDetail(ownerID, map[string]any{"reason": "invalid_credentials"})
	if detail["reason"] != "invalid_credentials" {
		t.Fatalf("reason lost: %+v", detail)
	}
	if detail["credential_user_id"] != ownerID.String() {
		t.Fatalf("credential owner missing: %+v", detail)
	}
	standalone := loginCredentialDetail(uuid.Nil, nil)
	if len(standalone) != 0 {
		t.Fatalf("standalone detail = %+v", standalone)
	}
}
