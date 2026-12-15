package httpapi

import (
	"net/url"
	"strconv"
	"strings"
)

const (
	consoleUsersPageSize   = 25
	consoleClientsPageSize = 20
	consoleSAMLPageSize    = 20
	consoleSpacesPageSize  = 20
	consoleAuditPageSize   = 50
)

var (
	consoleUserStatuses   = []string{"active", "pending", "disabled", "archived"}
	consoleClientStatuses = []string{"public", "confidential"}
	consoleSAMLStatuses   = []string{"enabled", "disabled"}
	consoleSpaceStatuses  = []string{"pending", "ready"}
	consoleAuditOutcomes  = []string{"success", "failure", "denied", "error"}
)

// listPageState is the pagination metadata shared by the console list views.
type listPageState struct {
	Page      int
	PageSize  int
	Total     int
	PageCount int
	PrevURL   string
	NextURL   string
}

// parsePageParam converts the raw page query parameter to a 1-based page.
func parsePageParam(raw string) int {
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || value < 1 {
		return 1
	}
	return value
}

// clampPage bounds a requested page to the available pages and reports the page count.
func clampPage(page, total, pageSize int) (int, int) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 1
	}
	if total <= 0 {
		return 1, 0
	}
	pageCount := (total + pageSize - 1) / pageSize
	if page > pageCount {
		page = pageCount
	}
	return page, pageCount
}

// parseListFilter keeps an allowed filter value and treats blank or unknown values as
// "no filter", matching the existing all-items semantics.
func parseListFilter(raw string, allowed ...string) string {
	raw = strings.TrimSpace(raw)
	for _, candidate := range allowed {
		if raw == candidate {
			return raw
		}
	}
	return ""
}

// consolePageURL builds one list URL with all filters preserved and exactly one page
// encoding. The input query values are expected to be decoded (url.Values).
func consolePageURL(base string, filters url.Values, page int) string {
	if page < 1 {
		page = 1
	}
	values := url.Values{}
	for key, entries := range filters {
		if key == "page" || key == "notice" {
			continue
		}
		values[key] = append([]string(nil), entries...)
	}
	values.Set("page", strconv.Itoa(page))
	return base + "?" + values.Encode()
}

// loadConsolePage loads a bounded page, clamps an oversized page to the last page and
// derives Prev/Next URLs. The loader is invoked again only when clamping changes the
// requested page.
func loadConsolePage[T any](base string, filters url.Values, page, pageSize int, load func(limit, offset int) ([]T, int, error)) ([]T, listPageState, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 1
	}
	requested := page
	items, total, err := load(pageSize, (requested-1)*pageSize)
	if err != nil {
		return nil, listPageState{}, err
	}
	page, pageCount := clampPage(requested, total, pageSize)
	if total > 0 && page != requested {
		items, total, err = load(pageSize, (page-1)*pageSize)
		if err != nil {
			return nil, listPageState{}, err
		}
		page, pageCount = clampPage(page, total, pageSize)
	}
	state := listPageState{Page: page, PageSize: pageSize, Total: total, PageCount: pageCount}
	if page > 1 {
		state.PrevURL = consolePageURL(base, filters, page-1)
	}
	if page < pageCount {
		state.NextURL = consolePageURL(base, filters, page+1)
	}
	return items, state, nil
}

// consoleCreatedSpaceURL points the post-create redirect at the new space, escaping the
// key once so the pending row is visible on page one.
func consoleCreatedSpaceURL(key string) string {
	values := url.Values{}
	values.Set("q", key)
	return "/console/spaces?" + values.Encode()
}

// consoleAuditVerifyURL keeps the audit filters but deliberately omits page so the
// verification action is independent of pagination.
func consoleAuditVerifyURL(action, outcome string) string {
	values := url.Values{}
	values.Set("verify", "1")
	if action != "" {
		values.Set("action", action)
	}
	if outcome != "" {
		values.Set("outcome", outcome)
	}
	return "/console/audit?" + values.Encode()
}
