// Package scim implements the protocol pieces of SCIM 2.0 that do not depend on
// PostgreSQL: resource representations, filter parsing, PATCH interpretation, token
// hashing and error bodies. Transport and persistence live in the httpapi and store
// packages respectively.
package scim

import (
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// SCIM schema identifiers used by Atrium.
const (
	UserSchema                  = "urn:ietf:params:scim:schemas:core:2.0:User"
	GroupSchema                 = "urn:ietf:params:scim:schemas:core:2.0:Group"
	ServiceProviderConfigSchema = "urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"
	ResourceTypeSchema          = "urn:ietf:params:scim:schemas:core:2.0:ResourceType"
	SchemaSchema                = "urn:ietf:params:scim:schemas:core:2.0:Schema"
	ListResponseSchema          = "urn:ietf:params:scim:api:messages:2.0:ListResponse"
	ErrorSchema                 = "urn:ietf:params:scim:api:messages:2.0:Error"
	PatchOpSchema               = "urn:ietf:params:scim:api:messages:2.0:PatchOp"
)

// Pagination limits. SCIM clients may ask for fewer resources, never for more.
const (
	DefaultCount = 100
	MaxCount     = 100
)

// Meta is the common SCIM resource metadata.
type Meta struct {
	ResourceType string `json:"resourceType"`
	Created      string `json:"created,omitempty"`
	LastModified string `json:"lastModified,omitempty"`
	Location     string `json:"location,omitempty"`
}

// Name is the core User name complex attribute.
type Name struct {
	Formatted string `json:"formatted,omitempty"`
}

// Email is one entry of the core User emails multi-valued attribute.
type Email struct {
	Value   string `json:"value"`
	Type    string `json:"type,omitempty"`
	Primary bool   `json:"primary,omitempty"`
}

// User is the SCIM core User representation exposed by Atrium.
type User struct {
	Schemas  []string `json:"schemas"`
	ID       string   `json:"id"`
	UserName string   `json:"userName"`
	Name     Name     `json:"name"`
	Emails   []Email  `json:"emails"`
	Active   bool     `json:"active"`
	Meta     Meta     `json:"meta"`
}

// Member is one entry of the core Group members multi-valued attribute.
type Member struct {
	Value   string `json:"value"`
	Display string `json:"display,omitempty"`
	Type    string `json:"type,omitempty"`
}

// Group is the SCIM core Group representation exposed by Atrium.
type Group struct {
	Schemas     []string `json:"schemas"`
	ID          string   `json:"id"`
	DisplayName string   `json:"displayName"`
	Members     []Member `json:"members"`
	Meta        Meta     `json:"meta"`
}

// ListResponse is the SCIM list envelope.
type ListResponse struct {
	Schemas      []string `json:"schemas"`
	TotalResults int      `json:"totalResults"`
	StartIndex   int      `json:"startIndex"`
	ItemsPerPage int      `json:"itemsPerPage"`
	Resources    any      `json:"Resources"`
}

// Error is the SCIM error response body.
type Error struct {
	Schemas  []string `json:"schemas"`
	Detail   string   `json:"detail"`
	Status   string   `json:"status"`
	ScimType string   `json:"scimType,omitempty"`
}

// ErrorBody builds an error response for an HTTP status.
func ErrorBody(status int, scimType, detail string) Error {
	return Error{
		Schemas:  []string{ErrorSchema},
		Detail:   detail,
		Status:   strconv.Itoa(status),
		ScimType: scimType,
	}
}

// ListBody builds a list response with a non-nil resource array.
func ListBody(startIndex, count, total int, resources any) ListResponse {
	return ListResponse{
		Schemas:      []string{ListResponseSchema},
		TotalResults: total,
		StartIndex:   startIndex,
		ItemsPerPage: count,
		Resources:    resources,
	}
}

// UserResource maps a stored account onto the SCIM User representation. It never carries
// credential material.
func UserResource(id, userName, displayName, email string, active bool, created, updated time.Time, location string) User {
	if displayName == "" {
		displayName = userName
	}
	return User{
		Schemas:  []string{UserSchema},
		ID:       id,
		UserName: userName,
		Name:     Name{Formatted: displayName},
		Emails:   []Email{{Value: email, Primary: true}},
		Active:   active,
		Meta: Meta{
			ResourceType: "User",
			Created:      created.UTC().Format(time.RFC3339),
			LastModified: updated.UTC().Format(time.RFC3339),
			Location:     location,
		},
	}
}

// GroupResource maps a stored membership group onto the SCIM Group representation.
func GroupResource(id, displayName string, members []Member, created, updated time.Time, location string) Group {
	if members == nil {
		members = []Member{}
	}
	return Group{
		Schemas:     []string{GroupSchema},
		ID:          id,
		DisplayName: displayName,
		Members:     members,
		Meta: Meta{
			ResourceType: "Group",
			Created:      created.UTC().Format(time.RFC3339),
			LastModified: updated.UTC().Format(time.RFC3339),
			Location:     location,
		},
	}
}

// HashToken returns the SHA-256 digest used to persist SCIM bearer tokens. Plaintext
// tokens are never written to the database.
func HashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// ParsePagination validates startIndex and count. startIndex is 1-based; count is capped
// at MaxCount and may be zero, which asks for the totals without resources.
func ParsePagination(rawStartIndex, rawCount string) (startIndex, count int, err error) {
	startIndex = 1
	if raw := strings.TrimSpace(rawStartIndex); raw != "" {
		value, parseErr := strconv.Atoi(raw)
		if parseErr != nil || value < 1 {
			return 0, 0, fmt.Errorf("startIndex 必须是不小于 1 的整数")
		}
		startIndex = value
	}
	count = DefaultCount
	if raw := strings.TrimSpace(rawCount); raw != "" {
		value, parseErr := strconv.Atoi(raw)
		if parseErr != nil || value < 0 {
			return 0, 0, fmt.Errorf("count 必须是非负整数")
		}
		count = value
		if count > MaxCount {
			count = MaxCount
		}
	}
	return startIndex, count, nil
}
