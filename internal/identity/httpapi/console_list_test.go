package httpapi

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestParsePageParam(t *testing.T) {
	cases := []struct {
		raw  string
		want int
	}{
		{"", 1},
		{"   ", 1},
		{"0", 1},
		{"-4", 1},
		{"abc", 1},
		{"1", 1},
		{"7", 7},
		{" 12 ", 12},
		{"999999999999999999999999", 1},
	}
	for _, tc := range cases {
		if got := parsePageParam(tc.raw); got != tc.want {
			t.Fatalf("parsePageParam(%q) = %d, want %d", tc.raw, got, tc.want)
		}
	}
}

func TestClampPage(t *testing.T) {
	cases := []struct {
		name          string
		page          int
		total         int
		pageSize      int
		wantPage      int
		wantPageCount int
	}{
		{"empty", 5, 0, 25, 1, 0},
		{"first page", 1, 25, 25, 1, 1},
		{"within", 2, 26, 25, 2, 2},
		{"last page", 3, 51, 25, 3, 3},
		{"beyond total", 9, 45, 20, 3, 3},
		{"below one", 0, 45, 20, 1, 3},
		{"single row", 8, 1, 50, 1, 1},
	}
	for _, tc := range cases {
		page, pageCount := clampPage(tc.page, tc.total, tc.pageSize)
		if page != tc.wantPage || pageCount != tc.wantPageCount {
			t.Fatalf("%s: clampPage() = %d, %d; want %d, %d", tc.name, page, pageCount, tc.wantPage, tc.wantPageCount)
		}
	}
}

func TestParseListFilter(t *testing.T) {
	cases := []struct {
		raw     string
		allowed []string
		want    string
	}{
		{" active ", consoleUserStatuses, "active"},
		{"archived", consoleUserStatuses, "archived"},
		{"public", consoleClientStatuses, "public"},
		{"confidential", consoleClientStatuses, "confidential"},
		{"enabled", consoleSAMLStatuses, "enabled"},
		{"disabled", consoleSAMLStatuses, "disabled"},
		{"pending", consoleSpaceStatuses, "pending"},
		{"ready", consoleSpaceStatuses, "ready"},
		{"denied", consoleAuditOutcomes, "denied"},
		{"error", consoleAuditOutcomes, "error"},
		{"ACTIVE", consoleUserStatuses, ""},
		{"bogus", consoleUserStatuses, ""},
		{"", consoleUserStatuses, ""},
	}
	for _, tc := range cases {
		if got := parseListFilter(tc.raw, tc.allowed...); got != tc.want {
			t.Fatalf("parseListFilter(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestConsolePageURLPreservesFiltersWithoutDoubleEncoding(t *testing.T) {
	filters := url.Values{}
	filters.Set("q", "100% & x_y + space")
	filters.Set("status", "active")
	filters.Set("page", "9")
	filters.Set("notice", "ignored")
	got := consolePageURL("/console/users", filters, 2)
	if strings.Contains(got, "notice") || strings.Contains(got, "%2525") || strings.Contains(got, "%2520") {
		t.Fatalf("URL leaked notice or double-encoded: %s", got)
	}
	parsed, err := url.Parse(got)
	if err != nil {
		t.Fatalf("parse %q: %v", got, err)
	}
	query := parsed.Query()
	if parsed.Path != "/console/users" || query.Get("q") != "100% & x_y + space" ||
		query.Get("status") != "active" || query.Get("page") != "2" {
		t.Fatalf("URL = %s, query = %#v", got, query)
	}
	if filters.Get("page") != "9" {
		t.Fatalf("input filters mutated: %#v", filters)
	}
}

func TestConsoleCreatedSpaceURLKeepsKeyLiteral(t *testing.T) {
	key := "space & co/100%"
	target := consoleCreatedSpaceURL(key)
	if strings.Contains(target, "%2525") || strings.Contains(target, "%2520") {
		t.Fatalf("target double-encoded: %s", target)
	}
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatalf("parse %q: %v", target, err)
	}
	if parsed.Path != "/console/spaces" || parsed.Query().Get("q") != key {
		t.Fatalf("target = %s, query = %#v", target, parsed.Query())
	}
	request := httptest.NewRequest(http.MethodGet, "/console/spaces", nil)
	recorder := httptest.NewRecorder()
	consoleRedirect(recorder, request, target, "空间已创建，等待同步服务开通房间")
	if recorder.Code != http.StatusFound {
		t.Fatalf("redirect status = %d", recorder.Code)
	}
	location, err := url.Parse(recorder.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse location: %v", err)
	}
	query := location.Query()
	if location.Path != "/console/spaces" || query.Get("q") != key || query.Get("notice") == "" {
		t.Fatalf("location = %s, query = %#v", location, query)
	}
}

func TestConsoleAuditVerifyURLKeepsFiltersAndDropsPage(t *testing.T) {
	got := consoleAuditVerifyURL("identity.user. & more", "denied")
	parsed, err := url.Parse(got)
	if err != nil {
		t.Fatalf("parse %q: %v", got, err)
	}
	query := parsed.Query()
	if parsed.Path != "/console/audit" || query.Get("verify") != "1" ||
		query.Get("action") != "identity.user. & more" || query.Get("outcome") != "denied" {
		t.Fatalf("verify URL = %s, query = %#v", got, query)
	}
	if query.Has("page") {
		t.Fatalf("verify URL carries a page: %s", got)
	}
}

func TestLoadConsolePageClampsToLastPage(t *testing.T) {
	type call struct{ limit, offset int }
	var calls []call
	const total = 45
	load := func(limit, offset int) ([]int, int, error) {
		calls = append(calls, call{limit, offset})
		items := []int{}
		for index := offset; index < total && index < offset+limit; index++ {
			items = append(items, index+1)
		}
		return items, total, nil
	}
	items, state, err := loadConsolePage("/console/users", url.Values{"q": {"a b"}}, 9, 20, load)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0] != (call{20, 160}) || calls[1] != (call{20, 40}) {
		t.Fatalf("loader calls = %#v", calls)
	}
	if len(items) != 5 || items[0] != 41 || items[4] != 45 {
		t.Fatalf("items = %v", items)
	}
	if state.Page != 3 || state.PageCount != 3 || state.Total != total || state.PageSize != 20 {
		t.Fatalf("state = %+v", state)
	}
	if state.PrevURL != "/console/users?page=2&q=a+b" || state.NextURL != "" {
		t.Fatalf("URLs = prev %q next %q", state.PrevURL, state.NextURL)
	}
}

func TestLoadConsolePageMiddleAndEmpty(t *testing.T) {
	var calls int
	items, state, err := loadConsolePage("/console/spaces", url.Values{"status": {"ready"}}, 2, 20,
		func(limit, offset int) ([]int, int, error) {
			calls++
			return []int{offset + 1}, 45, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || len(items) != 1 || items[0] != 21 {
		t.Fatalf("calls=%d items=%v", calls, items)
	}
	if state.Page != 2 || state.PageCount != 3 ||
		state.PrevURL != "/console/spaces?page=1&status=ready" ||
		state.NextURL != "/console/spaces?page=3&status=ready" {
		t.Fatalf("state = %+v", state)
	}

	calls = 0
	items, state, err = loadConsolePage("/console/spaces", nil, 4, 20,
		func(limit, offset int) ([]int, int, error) {
			calls++
			return []int{}, 0, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || len(items) != 0 {
		t.Fatalf("empty calls=%d items=%v", calls, items)
	}
	if state.Page != 1 || state.PageCount != 0 || state.PrevURL != "" || state.NextURL != "" {
		t.Fatalf("empty state = %+v", state)
	}
}
