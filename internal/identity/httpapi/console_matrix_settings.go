package httpapi

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/atrium-platform/atrium/internal/federation/matrixctl"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/envfile"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
	"github.com/atrium-platform/atrium/internal/setup"
)

const ulidAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

var (
	upstreamIDPattern = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}$`)
	matrixValueUnsafe = regexp.MustCompile("[\x00-\x1f\x7f]")
)

// matrixDeploymentBrand is the deployment-wide branding form on the Matrix page.
type matrixDeploymentBrand struct {
	Name         string
	PrimaryColor string
	LogoURI      string
	PolicyURI    string
	TOSURI       string
}

func deploymentBrandFromEnv(env map[string]string) matrixDeploymentBrand {
	return matrixDeploymentBrand{
		Name:         env["ATRIUM_BRAND_NAME"],
		PrimaryColor: env["ATRIUM_BRAND_PRIMARY_COLOR"],
		LogoURI:      env["ATRIUM_BRAND_LOGO_URI"],
		PolicyURI:    env["ATRIUM_BRAND_POLICY_URI"],
		TOSURI:       env["ATRIUM_BRAND_TOS_URI"],
	}
}

func validateBrandURI(value string) error {
	if value == "" {
		return nil
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return errors.New("必须是绝对 http(s) 地址")
	}
	if parsed.User != nil {
		return errors.New("不能包含用户信息")
	}
	return nil
}

// deploymentBrandUpdates validates the form and returns every global branding
// key, so clearing a URI removes it from the rendered deployment.
func deploymentBrandUpdates(brand matrixDeploymentBrand) (map[string]string, error) {
	name := strings.TrimSpace(brand.Name)
	if name == "" || utf8.RuneCountInString(name) > 80 {
		return nil, errors.New("部署品牌名称不能为空且不能超过 80 个字符")
	}
	if matrixValueUnsafe.MatchString(name) {
		return nil, errors.New("部署品牌名称包含不安全字符")
	}
	color := strings.TrimSpace(brand.PrimaryColor)
	if color != "" && !brandColorPattern.MatchString(color) {
		return nil, errors.New("部署品牌颜色必须是 #rrggbb")
	}
	uris := map[string]string{
		"ATRIUM_BRAND_LOGO_URI":   strings.TrimSpace(brand.LogoURI),
		"ATRIUM_BRAND_POLICY_URI": strings.TrimSpace(brand.PolicyURI),
		"ATRIUM_BRAND_TOS_URI":    strings.TrimSpace(brand.TOSURI),
	}
	for key, value := range uris {
		if matrixValueUnsafe.MatchString(value) {
			return nil, fmt.Errorf("%s 包含不安全字符", key)
		}
		if err := validateBrandURI(value); err != nil {
			return nil, fmt.Errorf("%s 无效：%w", key, err)
		}
	}
	updates := map[string]string{
		"ATRIUM_BRAND_NAME":          name,
		"ATRIUM_BRAND_PRIMARY_COLOR": color,
	}
	for key, value := range uris {
		updates[key] = value
	}
	return updates, nil
}

// applyDeploymentBranding writes the environment atomically and reconciles the
// deployment. Tests use it to observe apply failure without a database.
func (s *Server) applyDeploymentBranding(ctx context.Context, updates map[string]string) (matrixctl.ApplyResult, error) {
	if s.cfg.EnvFile == "" {
		return matrixctl.ApplyResult{}, errors.New("当前进程未通过环境文件启动")
	}
	if err := mergeEnvAtomic(s.cfg.EnvFile, updates); err != nil {
		return matrixctl.ApplyResult{}, err
	}
	return s.applyMatrix(ctx)
}

func (s *Server) consoleMatrixBrandingSave(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "deployment.settings.write") {
		return
	}
	if s.cfg.EnvFile == "" {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, "当前进程未通过环境文件启动，无法修改部署品牌。")
		return
	}
	if s.matrix == nil {
		s.renderMatrixMessage(w, r, http.StatusServiceUnavailable, "Matrix 控制面未启用，无法应用部署品牌。")
		return
	}
	updates, err := deploymentBrandUpdates(matrixDeploymentBrand{
		Name:         r.PostFormValue("brand_name"),
		PrimaryColor: r.PostFormValue("brand_color"),
		LogoURI:      r.PostFormValue("brand_logo_uri"),
		PolicyURI:    r.PostFormValue("brand_policy_uri"),
		TOSURI:       r.PostFormValue("brand_tos_uri"),
	})
	if err != nil {
		data := s.newMatrixStatusData(ctx)
		data.Error = i18n.FromContext(ctx).T(err.Error())
		s.renderConsole(w, http.StatusBadRequest, "console_matrix", data)
		return
	}
	extendMatrixWriteDeadline(w)
	result, applyErr := s.applyDeploymentBranding(ctx, updates)
	detail := map[string]any{
		"brand_name": updates["ATRIUM_BRAND_NAME"], "brand_color": updates["ATRIUM_BRAND_PRIMARY_COLOR"],
	}
	if applyErr != nil {
		detail["error"] = applyErr.Error()
		s.auditMatrix(ctx, r, state, "matrix.branding.sync", "deployment", "branding", "failure", detail)
		data := s.newMatrixStatusData(ctx)
		data.Error = i18n.FromContext(ctx).T("部署品牌保存失败：") + applyErr.Error()
		s.renderConsole(w, http.StatusBadGateway, "console_matrix", data)
		return
	}
	detail["changed"] = result.Changed
	detail["recreated"] = result.Recreated
	s.auditMatrix(ctx, r, state, "matrix.branding.sync", "deployment", "branding", "success", detail)
	data := s.newMatrixStatusData(ctx)
	data.Notice = i18n.FromContext(ctx).T("部署品牌已保存并应用")
	s.renderConsole(w, http.StatusOK, "console_matrix", data)
}

// newProviderID builds a Crockford base32 ULID for the MAS upstream provider.
func newProviderID(now time.Time) (string, error) {
	var entropy [10]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", err
	}
	return encodeProviderID(now, entropy), nil
}

// encodeProviderID encodes the 48-bit millisecond timestamp and 80-bit entropy
// as a ULID. The 128-bit value occupies the low bits of the 130-bit base32
// representation, so the first character only carries three bits.
func encodeProviderID(now time.Time, entropy [10]byte) string {
	var raw [16]byte
	millis := uint64(now.UnixMilli())
	for index := 5; index >= 0; index-- {
		raw[index] = byte(millis)
		millis >>= 8
	}
	copy(raw[6:], entropy[:])
	value := new(big.Int).SetBytes(raw[:])
	digits := make([]byte, 26)
	mask := big.NewInt(31)
	for index := 25; index >= 0; index-- {
		digit := new(big.Int).And(value, mask)
		digits[index] = ulidAlphabet[digit.Int64()]
		value.Rsh(value, 5)
	}
	return string(digits)
}

func lastPathSegment(raw string) string {
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	path := strings.TrimRight(parsed.Path, "/")
	if index := strings.LastIndexByte(path, '/'); index >= 0 {
		return path[index+1:]
	}
	return path
}

// prepareMatrixEnable produces the ATRIUM_MATRIX_* updates for enabling an
// existing deployment. Tokens are reused from the environment when present;
// missing tokens and callback provider IDs are generated.
func prepareMatrixEnable(env map[string]string, cfg *config.Config, now time.Time) (map[string]string, error) {
	serverName := strings.TrimSpace(firstNonEmpty(cfg.Matrix.ServerName, env["ATRIUM_MATRIX_SERVER_NAME"]))
	if !installationDomainPattern.MatchString(serverName) {
		return nil, errors.New("Matrix 服务器名称无效，请先在安装配置中填写")
	}
	answers := setup.Answers{
		Mode:             setup.ModeMatrix,
		MatrixServerName: serverName,
	}
	defaultURL := "https://" + serverName
	answers.MatrixHomeserverURL = strings.TrimSpace(firstNonEmpty(cfg.Matrix.HomeserverURL, env["ATRIUM_MATRIX_HOMESERVER_URL"]))
	if answers.MatrixHomeserverURL == "" {
		answers.MatrixHomeserverURL = defaultURL
	}
	answers.MatrixAdminURL = strings.TrimSpace(firstNonEmpty(cfg.Matrix.AdminURL, env["ATRIUM_MATRIX_ADMIN_URL"]))
	if answers.MatrixAdminURL == "" {
		answers.MatrixAdminURL = defaultURL
	}
	// The database is authoritative for existing runtime values; the environment
	// mirror only supplies deployment-generated material.
	for envName, value := range map[string]string{
		"ATRIUM_MATRIX_AS_TOKEN":        cfg.Matrix.ASToken,
		"ATRIUM_MATRIX_HS_TOKEN":        cfg.Matrix.HSToken,
		"ATRIUM_MATRIX_ADMIN_TOKEN":     cfg.Matrix.AdminToken,
		"ATRIUM_MATRIX_REDIRECT_URI":    cfg.Matrix.RedirectURI,
		"ATRIUM_MATRIX_BACKCHANNEL_URI": cfg.Matrix.BackchannelURI,
	} {
		if value != "" {
			env[envName] = value
		}
	}
	if err := answers.EnsureMatrixSecrets(env); err != nil {
		return nil, fmt.Errorf("生成 Matrix 令牌失败：%w", err)
	}
	redirect := strings.TrimSpace(env["ATRIUM_MATRIX_REDIRECT_URI"])
	backchannel := strings.TrimSpace(env["ATRIUM_MATRIX_BACKCHANNEL_URI"])
	providerID := ""
	if candidate := lastPathSegment(redirect); upstreamIDPattern.MatchString(candidate) {
		providerID = candidate
	} else if candidate := lastPathSegment(backchannel); upstreamIDPattern.MatchString(candidate) {
		providerID = candidate
	}
	if providerID == "" {
		generated, err := newProviderID(now)
		if err != nil {
			return nil, fmt.Errorf("生成上游提供方标识失败：%w", err)
		}
		providerID = generated
	}
	base := "https://" + serverName
	if redirect == "" {
		redirect = base + "/upstream/callback/" + providerID
	}
	if backchannel == "" {
		backchannel = base + "/upstream/backchannel-logout/" + providerID
	}
	updates := map[string]string{
		"ATRIUM_MATRIX_SERVER_NAME":     serverName,
		"ATRIUM_MATRIX_HOMESERVER_URL":  answers.MatrixHomeserverURL,
		"ATRIUM_MATRIX_ADMIN_URL":       answers.MatrixAdminURL,
		"ATRIUM_MATRIX_AS_TOKEN":        answers.MatrixASToken,
		"ATRIUM_MATRIX_HS_TOKEN":        answers.MatrixHSToken,
		"ATRIUM_MATRIX_ADMIN_TOKEN":     answers.MatrixAdminToken,
		"ATRIUM_MATRIX_REDIRECT_URI":    redirect,
		"ATRIUM_MATRIX_BACKCHANNEL_URI": backchannel,
	}
	return updates, nil
}

func (s *Server) consoleMatrixEnable(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "deployment.settings.write") {
		return
	}
	if s.matrix == nil {
		s.renderMatrixMessage(w, r, http.StatusServiceUnavailable, "Matrix 控制面未启用，无法启用 Matrix。")
		return
	}
	if s.cfg.EnvFile == "" {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, "当前进程未通过环境文件启动，无法启用 Matrix。")
		return
	}
	if strings.TrimSpace(r.PostFormValue("confirm")) != "ENABLE" {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, "请输入 ENABLE 确认启用 Matrix。")
		return
	}
	env, err := envfile.Read(s.cfg.EnvFile)
	if err != nil {
		s.renderMatrixMessage(w, r, http.StatusInternalServerError, "读取环境文件失败："+err.Error())
		return
	}
	updates, err := prepareMatrixEnable(env, s.cfg, s.now())
	if err != nil {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, err.Error())
		return
	}
	// Persist the Matrix integration in the runtime catalogue before mirroring it for
	// the deployment scripts; the database is what identityd and syncsd reload.
	if err := s.saveMirroredSettings(ctx, updates, state.User.ID.String()); err != nil {
		s.auditMatrix(ctx, r, state, "matrix.enable", "deployment", "matrix", "failure", map[string]any{"error": err.Error()})
		s.renderMatrixMessage(w, r, http.StatusBadRequest, "保存 Matrix 配置失败："+err.Error())
		return
	}
	if err := mergeEnvAtomic(s.cfg.EnvFile, updates); err != nil {
		s.auditMatrix(ctx, r, state, "matrix.enable", "deployment", "matrix", "failure", map[string]any{"error": err.Error()})
		s.renderMatrixMessage(w, r, http.StatusInternalServerError, "写入 Matrix 配置失败："+err.Error())
		return
	}
	extendMatrixWriteDeadline(w)
	if err := s.enableMatrix(ctx); err != nil {
		s.auditMatrix(ctx, r, state, "matrix.enable", "deployment", "matrix", "failure", map[string]any{"error": err.Error()})
		data := s.newMatrixStatusData(ctx)
		data.Error = i18n.FromContext(ctx).T("启用 Matrix 失败：") + err.Error()
		s.renderConsole(w, http.StatusBadGateway, "console_matrix", data)
		return
	}
	s.auditMatrix(ctx, r, state, "matrix.enable", "deployment", "matrix", "success", map[string]any{"server_name": updates["ATRIUM_MATRIX_SERVER_NAME"]})
	s.scheduleRestart()
	data := s.newMatrixStatusData(ctx)
	data.Notice = i18n.FromContext(ctx).T("Matrix 已启用。服务将在数秒后重启以加载新的令牌。")
	s.renderConsole(w, http.StatusOK, "console_matrix", data)
}

func (s *Server) consoleMatrixDisable(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "deployment.settings.write") {
		return
	}
	if s.matrix == nil {
		s.renderMatrixMessage(w, r, http.StatusServiceUnavailable, "Matrix 控制面未启用，无法禁用 Matrix。")
		return
	}
	if strings.TrimSpace(r.PostFormValue("confirm")) != "DISABLE" {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, "请输入 DISABLE 确认禁用 Matrix。")
		return
	}
	extendMatrixWriteDeadline(w)
	if err := s.disableMatrix(ctx); err != nil {
		s.auditMatrix(ctx, r, state, "matrix.disable", "deployment", "matrix", "failure", map[string]any{"error": err.Error()})
		data := s.newMatrixStatusData(ctx)
		data.Error = i18n.FromContext(ctx).T("禁用 Matrix 失败：") + err.Error()
		s.renderConsole(w, http.StatusBadGateway, "console_matrix", data)
		return
	}
	s.auditMatrix(ctx, r, state, "matrix.disable", "deployment", "matrix", "success", nil)
	data := s.newMatrixStatusData(ctx)
	data.Notice = i18n.FromContext(ctx).T("Matrix 已禁用。令牌与数据保留，重新启用会复用现有令牌。")
	s.renderConsole(w, http.StatusOK, "console_matrix", data)
}
