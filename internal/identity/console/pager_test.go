package console

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

type pagerFixture struct {
	Locale    string
	Page      int
	PageSize  int
	Total     int
	PageCount int
	PrevURL   string
	NextURL   string
}

func (p pagerFixture) LocaleCode() string { return p.Locale }

func renderPager(t *testing.T, fixture pagerFixture) string {
	t.Helper()
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	renderer, err := New(bundle)
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	renderer.Render(recorder, 200, "console_pager", fixture)
	if recorder.Code != 200 {
		t.Fatalf("pager render status = %d", recorder.Code)
	}
	return recorder.Body.String()
}

func TestRenderConsolePagerLinksAndLocalization(t *testing.T) {
	body := renderPager(t, pagerFixture{
		Locale: "en-US", Page: 2, PageSize: 25, Total: 101, PageCount: 5,
		PrevURL: "/console/users?page=1&q=alice", NextURL: "/console/users?page=3&q=alice",
	})
	for _, want := range []string{
		"Table pagination", "Page 2 of 5", "101 items",
		`href="/console/users?page=1&amp;q=alice"`, `href="/console/users?page=3&amp;q=alice"`,
		"Previous page", "Next page",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("pager missing %q: %s", want, body)
		}
	}
}

func TestRenderConsolePagerDegradesWithMissingLinks(t *testing.T) {
	body := renderPager(t, pagerFixture{
		Locale: "zh-CN", Page: 1, PageSize: 25, Total: 3, PageCount: 1,
	})
	if strings.Contains(body, "href=") {
		t.Fatalf("pager rendered links without PrevURL/NextURL: %s", body)
	}
	if !strings.Contains(body, "disabled") || !strings.Contains(body, "上一页") || !strings.Contains(body, "下一页") {
		t.Fatalf("pager missing disabled state: %s", body)
	}
	if !strings.Contains(body, "第 1 / 1 页") || !strings.Contains(body, "3 项") {
		t.Fatalf("pager missing page/total: %s", body)
	}
}

func TestRenderConsolePagerHiddenWhenEmpty(t *testing.T) {
	body := strings.TrimSpace(renderPager(t, pagerFixture{Locale: "zh-CN", Page: 1, PageSize: 25}))
	if body != "" {
		t.Fatalf("empty pager rendered %q", body)
	}
}
