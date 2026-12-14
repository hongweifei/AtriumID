package httpapi

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestApplySocialLoginFields(t *testing.T) {
	form := url.Values{
		"github_client_id":     {"github-id"},
		"github_client_secret": {"github-secret"},
		"qq_app_id":            {"qq-id"},
		"qq_app_key":           {"qq-key"},
		"wechat_app_id":        {""},
		"wechat_app_secret":    {""},
	}
	request := httptest.NewRequest("POST", "/console/settings", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	updates := map[string]string{}
	if err := applySocialLoginFields(request, "https://id.example.test", map[string]string{}, updates); err != nil {
		t.Fatal(err)
	}
	if updates["ATRIUM_GITHUB_REDIRECT_URI"] != "https://id.example.test/upstream/github/callback" {
		t.Fatalf("GitHub 回调地址 = %q", updates["ATRIUM_GITHUB_REDIRECT_URI"])
	}
	if updates["ATRIUM_QQ_REDIRECT_URI"] != "https://id.example.test/upstream/qq/callback" {
		t.Fatalf("QQ 回调地址 = %q", updates["ATRIUM_QQ_REDIRECT_URI"])
	}
	if updates["ATRIUM_WECHAT_APP_ID"] != "" || updates["ATRIUM_WECHAT_REDIRECT_URI"] != "" {
		t.Fatalf("未配置微信时应清空：%#v", updates)
	}
}

func TestApplySocialLoginFieldsRequiresPair(t *testing.T) {
	form := url.Values{"github_client_id": {"github-id"}}
	request := httptest.NewRequest("POST", "/console/settings", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if err := applySocialLoginFields(request, "https://id.example.test", map[string]string{}, map[string]string{}); err == nil {
		t.Fatal("缺少密钥时应报错")
	}
}
