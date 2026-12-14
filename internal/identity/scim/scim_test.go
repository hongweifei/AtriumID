package scim

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestHashTokenIsSHA256(t *testing.T) {
	first := HashToken("secret-token")
	second := HashToken("secret-token")
	if len(first) != 32 {
		t.Fatalf("digest length = %d, want 32", len(first))
	}
	if string(first) != string(second) {
		t.Fatal("same token produced different digests")
	}
	if string(first) == "secret-token" || strings.Contains(string(first), "secret") {
		t.Fatal("digest contains plaintext")
	}
	if string(HashToken("other-token")) == string(first) {
		t.Fatal("different tokens produced the same digest")
	}
}

func TestErrorBodyAndUserResource(t *testing.T) {
	body, err := json.Marshal(ErrorBody(409, "uniqueness", "duplicate"))
	if err != nil {
		t.Fatalf("marshal error: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode error: %v", err)
	}
	if decoded["status"] != "409" || decoded["scimType"] != "uniqueness" {
		t.Fatalf("error body = %s", body)
	}
	schemas, ok := decoded["schemas"].([]any)
	if !ok || len(schemas) != 1 || schemas[0] != ErrorSchema {
		t.Fatalf("error schemas = %v", decoded["schemas"])
	}

	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	user := UserResource("id-1", "alice", "", "alice@example.test", true, created, created, "https://id.test/Users/id-1")
	if user.Schemas[0] != UserSchema || user.Name.Formatted != "alice" || !user.Active {
		t.Fatalf("user resource = %+v", user)
	}
	if len(user.Emails) != 1 || !user.Emails[0].Primary || user.Emails[0].Value != "alice@example.test" {
		t.Fatalf("user emails = %+v", user.Emails)
	}
	if user.Meta.ResourceType != "User" || user.Meta.Location != "https://id.test/Users/id-1" {
		t.Fatalf("user meta = %+v", user.Meta)
	}
}

func TestParseFilter(t *testing.T) {
	filter, err := ParseFilter(`userName eq "alice@example.test"`)
	if err != nil || filter == nil || filter.Attribute != "userName" || filter.Value != "alice@example.test" {
		t.Fatalf("userName filter = %+v, %v", filter, err)
	}
	filter, err = ParseFilter(`emails.value eq "alice@example.test"`)
	if err != nil || filter.Attribute != "emails.value" {
		t.Fatalf("emails filter = %+v, %v", filter, err)
	}
	filter, err = ParseFilter(`active eq false`)
	if err != nil || filter.ValueBool == nil || *filter.ValueBool {
		t.Fatalf("active filter = %+v, %v", filter, err)
	}
	filter, err = ParseFilter(`displayName eq "研发 组"`)
	if err != nil || filter.Value != "研发 组" {
		t.Fatalf("display filter = %+v, %v", filter, err)
	}
	for _, expression := range []string{
		`userName ne "alice"`,
		`userName eq "alice" and active eq true`,
		`userName eq`,
		`eq "alice"`,
		`userName eq "unterminated`,
	} {
		if _, err := ParseFilter(expression); !errors.Is(err, ErrInvalidFilter) {
			t.Fatalf("ParseFilter(%q) error = %v, want invalid filter", expression, err)
		}
	}
	if filter, err := ParseFilter("  "); err != nil || filter != nil {
		t.Fatalf("empty filter = %+v, %v", filter, err)
	}
}

func TestParsePagination(t *testing.T) {
	start, count, err := ParsePagination("", "")
	if err != nil || start != 1 || count != DefaultCount {
		t.Fatalf("defaults = %d, %d, %v", start, count, err)
	}
	start, count, err = ParsePagination("3", "500")
	if err != nil || start != 3 || count != MaxCount {
		t.Fatalf("capped = %d, %d, %v", start, count, err)
	}
	start, count, err = ParsePagination("1", "0")
	if err != nil || start != 1 || count != 0 {
		t.Fatalf("zero count = %d, %d, %v", start, count, err)
	}
	if _, _, err := ParsePagination("0", ""); err == nil {
		t.Fatal("startIndex 0 accepted")
	}
	if _, _, err := ParsePagination("", "-1"); err == nil {
		t.Fatal("negative count accepted")
	}
}

func TestApplyUserPatch(t *testing.T) {
	operations := []PatchOperation{
		{Op: "replace", Path: "active", Value: json.RawMessage(`false`)},
		{Op: "replace", Path: "name.formatted", Value: json.RawMessage(`"Alice A"`)},
		{Op: "replace", Path: "emails", Value: json.RawMessage(`[{"value":"alice@example.test","primary":true}]`)},
		{Op: "replace", Path: "userName", Value: json.RawMessage(`"alice"`)},
	}
	changes, err := ApplyUserPatch(UserValues{UserName: "old", Active: true}, operations)
	if err != nil {
		t.Fatalf("apply patch: %v", err)
	}
	if changes.Active == nil || *changes.Active || changes.DisplayName == nil || *changes.DisplayName != "Alice A" ||
		changes.Email == nil || *changes.Email != "alice@example.test" || changes.UserName == nil || *changes.UserName != "alice" {
		t.Fatalf("changes = %+v", changes)
	}

	changes, err = ApplyUserPatch(UserValues{}, []PatchOperation{{
		Op: "replace", Value: json.RawMessage(`{"active":true,"name":{"formatted":"Root Name"},"emails":"root@example.test"}`),
	}})
	if err != nil || changes.Active == nil || !*changes.Active || *changes.DisplayName != "Root Name" || *changes.Email != "root@example.test" {
		t.Fatalf("root changes = %+v, %v", changes, err)
	}

	_, err = ApplyUserPatch(UserValues{}, []PatchOperation{{Op: "replace", Path: "password", Value: json.RawMessage(`"x"`)}})
	var operationErr *OperationError
	if !errors.As(err, &operationErr) || operationErr.ScimType != "invalidPath" {
		t.Fatalf("unsupported path error = %v", err)
	}
}

func TestApplyGroupPatch(t *testing.T) {
	operations := []PatchOperation{
		{Op: "replace", Path: "displayName", Value: json.RawMessage(`"研发组"`)},
		{Op: "add", Path: "members", Value: json.RawMessage(`[{"value":"user-1","display":"Alice"}]`)},
		{Op: "remove", Path: `members[value eq "user-2"]`},
		{Op: "replace", Path: "members", Value: json.RawMessage(`[{"value":"user-3"}]`)},
	}
	changes, err := ApplyGroupPatch(GroupValues{}, operations)
	if err != nil {
		t.Fatalf("apply group patch: %v", err)
	}
	if changes.DisplayName == nil || *changes.DisplayName != "研发组" {
		t.Fatalf("display name = %+v", changes.DisplayName)
	}
	if len(changes.MemberOps) != 3 || changes.MemberOps[0].Kind != "add" || changes.MemberOps[1].Kind != "remove" ||
		changes.MemberOps[1].Members[0].Value != "user-2" || changes.MemberOps[2].Kind != "replace" {
		t.Fatalf("member ops = %+v", changes.MemberOps)
	}
}

func TestParsePatch(t *testing.T) {
	operations, err := ParsePatch([]byte(`{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"active","value":false}]}`))
	if err != nil || len(operations) != 1 || operations[0].Op != "replace" {
		t.Fatalf("parse patch = %+v, %v", operations, err)
	}
	for _, body := range []string{
		`{"Operations":[]}`,
		`{"Operations":[{"op":"copy","path":"active","value":false}]}`,
		`{"Operations":[{"op":"replace","path":"active"}]}`,
		`{"Operations":[{"op":"remove"}]}`,
	} {
		if _, err := ParsePatch([]byte(body)); err == nil {
			t.Fatalf("ParsePatch(%s) accepted", body)
		}
	}
}
