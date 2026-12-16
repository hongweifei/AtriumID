package httpapi

import (
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/atrium-platform/atrium/internal/platform"
)

// The command palette shows a short list per source and never more than one
// screenful in total; the operator narrows the term instead of scrolling.
const (
	consoleSearchSourceLimit = 5
	consoleSearchResultLimit = 20
	// consoleSearchScanLimit bounds the directory scan for org units and groups
	// because the store exposes no search variant for them.
	consoleSearchScanLimit = 200
)

// consoleSearchResult is one palette entity. Label is the identifying key, meta
// carries the human name, and href is the page that opens it.
type consoleSearchResult struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
	Meta  string `json:"meta"`
	Href  string `json:"href"`
}

type consoleSearchResponse struct {
	Results []consoleSearchResult `json:"results"`
}

// consoleSearch feeds the command palette. Each source is read only when the
// operator may open its page, using the same permission keys as the page
// handlers, so the endpoint never discloses rows a console page would hide.
func (s *Server) consoleSearch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	results := make([]consoleSearchResult, 0)

	term := strings.TrimSpace(r.URL.Query().Get("q"))
	if utf8.RuneCountInString(term) >= 2 {
		if state.Permissions.Has("identity.user.read") {
			users, _, err := s.st.SearchUsersPage(ctx, state.Tenant.ID, term, "", consoleSearchSourceLimit, 0)
			if err != nil {
				platform.InternalError(w, r, s.log, err)
				return
			}
			for _, user := range users {
				results = appendConsoleSearch(results, consoleSearchResult{
					Kind: "user", Label: user.Username,
					Meta: consoleSearchMeta(user.DisplayName, user.Email),
					Href: "/console/users/" + user.ID.String(),
				})
			}
			units, err := s.st.ListOrgUnits(ctx, state.Tenant.ID)
			if err != nil {
				platform.InternalError(w, r, s.log, err)
				return
			}
			matched := 0
			for index, unit := range units {
				if index >= consoleSearchScanLimit || matched >= consoleSearchSourceLimit {
					break
				}
				if !consoleSearchMatches(term, unit.Key, unit.Name) {
					continue
				}
				matched++
				results = appendConsoleSearch(results, consoleSearchResult{
					Kind: "org_unit", Label: unit.Key, Meta: unit.Name,
					Href: "/console/directory",
				})
			}
			groups, err := s.st.ListGroups(ctx, state.Tenant.ID)
			if err != nil {
				platform.InternalError(w, r, s.log, err)
				return
			}
			matched = 0
			for index, group := range groups {
				if index >= consoleSearchScanLimit || matched >= consoleSearchSourceLimit {
					break
				}
				if !consoleSearchMatches(term, group.Key, group.Name) {
					continue
				}
				matched++
				results = appendConsoleSearch(results, consoleSearchResult{
					Kind: "group", Label: group.Key, Meta: group.Name,
					Href: "/console/directory",
				})
			}
		}
		if state.Permissions.Has("oidc.client.manage") {
			clients, _, err := s.st.ListClientsPage(ctx, state.Tenant.ID, term, "", consoleSearchSourceLimit, 0)
			if err != nil {
				platform.InternalError(w, r, s.log, err)
				return
			}
			for _, client := range clients {
				results = appendConsoleSearch(results, consoleSearchResult{
					Kind: "client", Label: client.ClientID, Meta: client.Name,
					Href: "/console/clients/" + url.PathEscape(client.ClientID),
				})
			}
		}
		if state.Permissions.Has("identity.role.read") {
			roles, _, err := s.st.ListRolesPage(ctx, state.Tenant.ID, term, consoleSearchSourceLimit, 0)
			if err != nil {
				platform.InternalError(w, r, s.log, err)
				return
			}
			for _, role := range roles {
				results = appendConsoleSearch(results, consoleSearchResult{
					Kind: "role", Label: role.Key, Meta: role.Name,
					Href: "/console/roles?q=" + url.QueryEscape(role.Key),
				})
			}
		}
		if state.Permissions.Has("collab.space.manage") {
			spaces, _, err := s.st.ListSpacesPage(ctx, state.Tenant.ID, term, "", consoleSearchSourceLimit, 0)
			if err != nil {
				platform.InternalError(w, r, s.log, err)
				return
			}
			for _, space := range spaces {
				results = appendConsoleSearch(results, consoleSearchResult{
					Kind: "space", Label: space.Key, Meta: space.Name,
					Href: "/console/spaces?q=" + url.QueryEscape(space.Key),
				})
			}
		}
	}

	platform.WriteJSON(w, http.StatusOK, consoleSearchResponse{Results: results})
}

// appendConsoleSearch enforces the overall result cap across sources.
func appendConsoleSearch(results []consoleSearchResult, item consoleSearchResult) []consoleSearchResult {
	if len(results) >= consoleSearchResultLimit {
		return results
	}
	return append(results, item)
}

// consoleSearchMatches reports a case-insensitive key or name match.
func consoleSearchMatches(term string, values ...string) bool {
	needle := strings.ToLower(term)
	for _, value := range values {
		if strings.Contains(strings.ToLower(value), needle) {
			return true
		}
	}
	return false
}

// consoleSearchMeta joins the secondary descriptors that are present.
func consoleSearchMeta(values ...string) string {
	parts := make([]string, 0, len(values))
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	return strings.Join(parts, " · ")
}
