package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/atrium-platform/atrium/internal/platform/envfile"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
	"github.com/atrium-platform/atrium/internal/platform/id"
)

const defaultUpstreamScope = "openid profile email offline_access"

// masUpstreamProvider is one direct MAS OAuth2 provider stored in
// ATRIUM_MAS_UPSTREAMS. ClientSecret is never rendered into a page.
type masUpstreamProvider struct {
	ID            string `json:"id"`
	Issuer        string `json:"issuer"`
	HumanName     string `json:"human_name"`
	ClientID      string `json:"client_id"`
	ClientSecret  string `json:"client_secret"`
	Scope         string `json:"scope"`
	DiscoveryMode string `json:"discovery_mode,omitempty"`
}

type masUpstreamView struct {
	ID            string
	Issuer        string
	HumanName     string
	ClientID      string
	Scope         string
	DiscoveryMode string
	HasSecret     bool
}

type matrixUpstreamsData struct {
	consoleView
	Available      bool
	EnvFile        string
	Providers      []masUpstreamView
	ProvidersError string
	DefaultID      string
	DefaultName    string
	DefaultIssuer  string
}

func parseMASUpstreams(raw string) ([]masUpstreamProvider, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var providers []masUpstreamProvider
	if err := json.Unmarshal([]byte(raw), &providers); err != nil {
		return nil, fmt.Errorf("ATRIUM_MAS_UPSTREAMS 不是有效的 JSON 数组：%w", err)
	}
	return providers, nil
}

func encodeMASUpstreams(providers []masUpstreamProvider) (string, error) {
	if providers == nil {
		providers = []masUpstreamProvider{}
	}
	encoded, err := json.Marshal(providers)
	if err != nil {
		return "", fmt.Errorf("编码上游提供方失败：%w", err)
	}
	return string(encoded), nil
}

func upstreamViews(providers []masUpstreamProvider) []masUpstreamView {
	views := make([]masUpstreamView, 0, len(providers))
	for _, provider := range providers {
		views = append(views, masUpstreamView{
			ID: provider.ID, Issuer: provider.Issuer, HumanName: provider.HumanName,
			ClientID: provider.ClientID, Scope: provider.Scope, DiscoveryMode: provider.DiscoveryMode,
			HasSecret: provider.ClientSecret != "",
		})
	}
	return views
}

func validateUpstreamValue(field, value string) error {
	if matrixValueUnsafe.MatchString(value) {
		return fmt.Errorf("%s 包含换行或控制字符", field)
	}
	return nil
}

func validateIssuerURL(raw string) error {
	if strings.ContainsAny(raw, " \t\r\n") {
		return errors.New("签发者不能包含空白或控制字符")
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.Scheme != "https" {
		return errors.New("签发者必须是绝对 https 地址")
	}
	if parsed.User != nil {
		return errors.New("签发者不能包含用户信息")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return errors.New("签发者不能包含查询或片段")
	}
	return nil
}

func normalizeUpstreamProvider(provider masUpstreamProvider) (masUpstreamProvider, error) {
	provider.ID = strings.TrimSpace(provider.ID)
	provider.Issuer = strings.TrimSpace(provider.Issuer)
	provider.HumanName = strings.TrimSpace(provider.HumanName)
	provider.ClientID = strings.TrimSpace(provider.ClientID)
	provider.Scope = strings.TrimSpace(provider.Scope)
	provider.DiscoveryMode = strings.TrimSpace(provider.DiscoveryMode)
	if provider.Scope == "" {
		provider.Scope = defaultUpstreamScope
	}
	if !upstreamIDPattern.MatchString(provider.ID) {
		return masUpstreamProvider{}, errors.New("提供方标识必须是 26 位大写 ULID")
	}
	if err := validateIssuerURL(provider.Issuer); err != nil {
		return masUpstreamProvider{}, err
	}
	if provider.HumanName == "" {
		return masUpstreamProvider{}, errors.New("显示名称不能为空")
	}
	if provider.ClientID == "" {
		return masUpstreamProvider{}, errors.New("客户端 ID 不能为空")
	}
	if provider.ClientSecret == "" {
		return masUpstreamProvider{}, errors.New("客户端密钥不能为空")
	}
	if provider.DiscoveryMode != "" && provider.DiscoveryMode != "oidc" && provider.DiscoveryMode != "insecure" {
		return masUpstreamProvider{}, errors.New("发现模式只能是 oidc、insecure 或留空")
	}
	for field, value := range map[string]string{
		"提供方标识": provider.ID, "签发者": provider.Issuer, "显示名称": provider.HumanName,
		"客户端 ID": provider.ClientID, "客户端密钥": provider.ClientSecret,
		"范围": provider.Scope, "发现模式": provider.DiscoveryMode,
	} {
		if err := validateUpstreamValue(field, value); err != nil {
			return masUpstreamProvider{}, err
		}
	}
	return provider, nil
}

// mergeUpstreamProvider adds or replaces one provider. A blank secret on an
// edit preserves the stored secret.
func mergeUpstreamProvider(existing []masUpstreamProvider, form masUpstreamProvider) ([]masUpstreamProvider, error) {
	form.ID = strings.TrimSpace(form.ID)
	index := -1
	for position, provider := range existing {
		if provider.ID == form.ID {
			index = position
			break
		}
	}
	if form.ClientSecret == "" {
		if index < 0 {
			return nil, errors.New("新增提供方必须填写客户端密钥")
		}
		form.ClientSecret = existing[index].ClientSecret
	}
	normalized, err := normalizeUpstreamProvider(form)
	if err != nil {
		return nil, err
	}
	if index >= 0 {
		updated := append([]masUpstreamProvider(nil), existing...)
		updated[index] = normalized
		return updated, nil
	}
	return append(append([]masUpstreamProvider(nil), existing...), normalized), nil
}

func deleteUpstreamProvider(existing []masUpstreamProvider, id string) ([]masUpstreamProvider, error) {
	id = strings.TrimSpace(id)
	for index, provider := range existing {
		if provider.ID != id {
			continue
		}
		updated := append([]masUpstreamProvider(nil), existing[:index]...)
		return append(updated, existing[index+1:]...), nil
	}
	return existing, errors.New("上游提供方不存在")
}

func accountServerProviderID(env map[string]string) string {
	providerID := lastPathSegment(env["ATRIUM_MATRIX_REDIRECT_URI"])
	if !upstreamIDPattern.MatchString(providerID) {
		providerID = lastPathSegment(env["ATRIUM_MATRIX_BACKCHANNEL_URI"])
		if !upstreamIDPattern.MatchString(providerID) {
			return ""
		}
	}
	return providerID
}

func (s *Server) newMatrixUpstreamsData(ctx context.Context) matrixUpstreamsData {
	data := matrixUpstreamsData{
		consoleView: s.newConsoleView(ctx, "Matrix 上游提供方", "matrix"),
		EnvFile:     s.cfg.EnvFile,
		Available:   s.cfg.EnvFile != "" && s.matrix != nil,
	}
	env, err := s.readMatrixEnv()
	if err != nil {
		data.ProvidersError = err.Error()
		return data
	}
	// The default provider is generated by setup.sh from the account server:
	// provider id is the MAS callback ULID and the issuer is the account server.
	data.DefaultID = accountServerProviderID(env)
	data.DefaultName = strings.TrimSpace(env["ATRIUM_BRAND_NAME"])
	if data.DefaultName == "" {
		data.DefaultName = "组织账号"
	}
	if s.cfg.Issuer != nil {
		data.DefaultIssuer = s.cfg.Issuer.String()
	}
	providers, err := parseMASUpstreams(env["ATRIUM_MAS_UPSTREAMS"])
	if err != nil {
		data.ProvidersError = err.Error()
		return data
	}
	data.Providers = upstreamViews(providers)
	return data
}

func (s *Server) readMatrixEnv() (map[string]string, error) {
	if s.cfg.EnvFile == "" {
		return nil, errors.New("当前进程未通过环境文件启动")
	}
	return envfile.Read(s.cfg.EnvFile)
}

func (s *Server) consoleMatrixUpstreams(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleRequireView(w, r, state, "deployment.settings.read") {
		return
	}
	data := s.newMatrixUpstreamsData(ctx)
	data.Notice = i18n.FromContext(ctx).T(r.URL.Query().Get("notice"))
	s.renderConsole(w, http.StatusOK, "console_matrix_upstreams", data)
}

func (s *Server) consoleMatrixUpstreamSave(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "deployment.settings.write") {
		return
	}
	if s.cfg.EnvFile == "" {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, "当前进程未通过环境文件启动，无法保存上游提供方。")
		return
	}
	if s.matrix == nil {
		s.renderMatrixMessage(w, r, http.StatusServiceUnavailable, "Matrix 控制面未启用，无法应用上游提供方。")
		return
	}
	env, err := s.readMatrixEnv()
	if err != nil {
		s.renderMatrixMessage(w, r, http.StatusInternalServerError, "读取环境文件失败："+err.Error())
		return
	}
	submittedID := strings.TrimSpace(r.PostFormValue("id"))
	if submittedID == "" {
		submittedID = id.NewULID()
	}
	if submittedID == accountServerProviderID(env) {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, "提供方标识不能与默认账号服务器 provider 相同。")
		return
	}
	existing, err := parseMASUpstreams(env["ATRIUM_MAS_UPSTREAMS"])
	if err != nil {
		s.renderMatrixMessage(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	updated, err := mergeUpstreamProvider(existing, masUpstreamProvider{
		ID:            submittedID,
		Issuer:        r.PostFormValue("issuer"),
		HumanName:     r.PostFormValue("human_name"),
		ClientID:      r.PostFormValue("client_id"),
		ClientSecret:  r.PostFormValue("client_secret"),
		Scope:         r.PostFormValue("scope"),
		DiscoveryMode: r.PostFormValue("discovery_mode"),
	})
	if err != nil {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, err.Error())
		return
	}
	encoded, err := encodeMASUpstreams(updated)
	if err != nil {
		s.renderMatrixMessage(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	extendMatrixWriteDeadline(w)
	if err := mergeEnvAtomic(s.cfg.EnvFile, map[string]string{"ATRIUM_MAS_UPSTREAMS": encoded}); err != nil {
		s.auditMatrix(ctx, r, state, "matrix.upstreams.save", "deployment", "matrix-upstreams", "failure", map[string]any{"error": err.Error()})
		s.renderMatrixMessage(w, r, http.StatusInternalServerError, "写入上游提供方失败："+err.Error())
		return
	}
	result, applyErr := s.applyMatrix(ctx)
	detail := map[string]any{"id": submittedID, "count": len(updated)}
	if applyErr != nil {
		detail["error"] = applyErr.Error()
		s.auditMatrix(ctx, r, state, "matrix.upstreams.save", "deployment", "matrix-upstreams", "failure", detail)
		data := s.newMatrixUpstreamsData(ctx)
		data.Error = i18n.FromContext(ctx).T("上游提供方已写入，但 Matrix 应用失败：") + applyErr.Error()
		s.renderConsole(w, http.StatusBadGateway, "console_matrix_upstreams", data)
		return
	}
	detail["changed"] = result.Changed
	s.auditMatrix(ctx, r, state, "matrix.upstreams.save", "deployment", "matrix-upstreams", "success", detail)
	consoleRedirect(w, r, "/console/matrix/upstreams", "上游提供方已保存并应用")
}

func (s *Server) consoleMatrixUpstreamDelete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "deployment.settings.write") {
		return
	}
	if s.cfg.EnvFile == "" {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, "当前进程未通过环境文件启动，无法删除上游提供方。")
		return
	}
	if s.matrix == nil {
		s.renderMatrixMessage(w, r, http.StatusServiceUnavailable, "Matrix 控制面未启用，无法应用上游提供方。")
		return
	}
	id := strings.TrimSpace(r.PostFormValue("id"))
	if strings.TrimSpace(r.PostFormValue("confirm")) != id {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, "确认字段必须与提供方标识完全一致。")
		return
	}
	env, err := s.readMatrixEnv()
	if err != nil {
		s.renderMatrixMessage(w, r, http.StatusInternalServerError, "读取环境文件失败："+err.Error())
		return
	}
	existing, err := parseMASUpstreams(env["ATRIUM_MAS_UPSTREAMS"])
	if err != nil {
		s.renderMatrixMessage(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	updated, err := deleteUpstreamProvider(existing, id)
	if err != nil {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, err.Error())
		return
	}
	encoded, err := encodeMASUpstreams(updated)
	if err != nil {
		s.renderMatrixMessage(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	extendMatrixWriteDeadline(w)
	if err := mergeEnvAtomic(s.cfg.EnvFile, map[string]string{"ATRIUM_MAS_UPSTREAMS": encoded}); err != nil {
		s.auditMatrix(ctx, r, state, "matrix.upstreams.delete", "deployment", "matrix-upstreams", "failure", map[string]any{"id": id, "error": err.Error()})
		s.renderMatrixMessage(w, r, http.StatusInternalServerError, "写入上游提供方失败："+err.Error())
		return
	}
	result, applyErr := s.applyMatrix(ctx)
	detail := map[string]any{"id": id, "count": len(updated)}
	if applyErr != nil {
		detail["error"] = applyErr.Error()
		s.auditMatrix(ctx, r, state, "matrix.upstreams.delete", "deployment", "matrix-upstreams", "failure", detail)
		data := s.newMatrixUpstreamsData(ctx)
		data.Error = i18n.FromContext(ctx).T("上游提供方已删除，但 Matrix 应用失败：") + applyErr.Error()
		s.renderConsole(w, http.StatusBadGateway, "console_matrix_upstreams", data)
		return
	}
	detail["changed"] = result.Changed
	s.auditMatrix(ctx, r, state, "matrix.upstreams.delete", "deployment", "matrix-upstreams", "success", detail)
	consoleRedirect(w, r, "/console/matrix/upstreams", "上游提供方已删除并应用")
}
