package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/atrium-platform/atrium/internal/federation/matrixctl"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/envfile"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

// matrixUpstream is the name and issuer of one MAS upstream provider. Secrets
// are never read or rendered.
type matrixUpstream struct {
	Name   string
	Issuer string
}

type matrixStatusData struct {
	consoleView
	Available         bool
	AdminEnabled      bool
	ServerName        string
	EnvFile           string
	HasStatus         bool
	Status            matrixctl.Status
	StatusError       string
	Apply             *matrixctl.ApplyResult
	Upstreams         []matrixUpstream
	UpstreamError     string
	Brand             matrixDeploymentBrand
	BrandAvailable    bool
	MASUpstreamCount  int
	MASUpstreamsError string
}

type matrixUsersData struct {
	consoleView
	Search    string
	From      int
	Limit     int
	Page      matrixctl.UserPage
	PrevURL   string
	NextURL   string
	ListError string
}

type matrixRoomsData struct {
	consoleView
	Search    string
	From      int
	Limit     int
	Page      matrixctl.RoomPage
	PrevURL   string
	NextURL   string
	ListError string
}

type matrixMediaData struct {
	consoleView
	ServerName string
	From       int
	Limit      int
	Page       matrixctl.MediaPage
	PrevURL    string
	NextURL    string
	ListError  string
}

type matrixServerData struct {
	consoleView
	Available    bool
	AdminEnabled bool
	ServerName   string
	Version      matrixctl.ServerVersion
}

type matrixLogsData struct {
	consoleView
	Service  string
	Tail     int
	Logs     string
	Services []string
}

func (s *Server) newMatrixStatusData(ctx context.Context) matrixStatusData {
	data := matrixStatusData{
		consoleView: s.newConsoleView(ctx, "Matrix", "matrix"),
		Available:   s.matrix != nil,
		EnvFile:     s.cfg.EnvFile,
	}
	if s.matrix != nil {
		data.AdminEnabled = s.matrix.AdminEnabled()
		data.ServerName = s.matrix.ServerName()
		status, err := s.matrixStatus(ctx)
		if err != nil {
			data.StatusError = err.Error()
		} else {
			data.Status, data.HasStatus = status, true
		}
	}
	data.Upstreams, data.UpstreamError = s.matrixUpstreams()
	data.BrandAvailable = s.cfg.EnvFile != "" && s.matrix != nil
	if env, err := s.readMatrixEnv(); err != nil {
		if s.cfg.EnvFile != "" {
			data.MASUpstreamsError = err.Error()
		}
	} else {
		data.Brand = deploymentBrandFromEnv(env)
		if providers, err := parseMASUpstreams(env["ATRIUM_MAS_UPSTREAMS"]); err != nil {
			data.MASUpstreamsError = err.Error()
		} else {
			data.MASUpstreamCount = len(providers)
		}
	}
	return data
}

// matrixUpstreams lists the MAS upstream providers recorded in atrium.env.
// MAS upstream_oauth2 configuration is written by setup.sh, so this view is
// deliberately read-only.
func (s *Server) matrixUpstreams() ([]matrixUpstream, string) {
	if s.cfg.EnvFile == "" {
		return nil, ""
	}
	env, err := envfile.Read(s.cfg.EnvFile)
	if err != nil {
		return nil, err.Error()
	}
	var upstreams []matrixUpstream
	if issuer := strings.TrimSpace(env["ATRIUM_UPSTREAM_ISSUER"]); issuer != "" {
		name := strings.TrimSpace(env["ATRIUM_UPSTREAM_NAME"])
		if name == "" {
			name = "统一身份"
		}
		upstreams = append(upstreams, matrixUpstream{Name: name, Issuer: issuer})
	}
	for _, provider := range []struct{ label, key string }{
		{"GitHub", "ATRIUM_GITHUB_CLIENT_ID"},
		{"QQ", "ATRIUM_QQ_APP_ID"},
		{"微信", "ATRIUM_WECHAT_APP_ID"},
	} {
		if strings.TrimSpace(env[provider.key]) != "" {
			upstreams = append(upstreams, matrixUpstream{Name: provider.label})
		}
	}
	return upstreams, ""
}

func (s *Server) auditMatrix(ctx context.Context, r *http.Request, state *consoleContext, action, targetType, targetID, outcome string, detail map[string]any) {
	err := s.st.InTx(ctx, func(tx *store.Store) error {
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: action, TargetType: targetType, TargetID: targetID, Outcome: outcome, Detail: detail,
		})
	})
	if err != nil {
		s.log.WarnContext(ctx, "record matrix audit failed", "action", action, "error", err)
	}
}

func (s *Server) renderMatrixMessage(w http.ResponseWriter, r *http.Request, status int, message string) {
	view := s.newConsoleView(r.Context(), "Matrix", "matrix")
	view.Error = i18n.FromContext(r.Context()).T(message)
	s.renderConsole(w, status, "console_message", view)
}

func (s *Server) consoleMatrix(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleRequireView(w, r, state, "deployment.settings.read") {
		return
	}
	data := s.newMatrixStatusData(ctx)
	data.Notice = i18n.FromContext(ctx).T(r.URL.Query().Get("notice"))
	s.renderConsole(w, http.StatusOK, "console_matrix", data)
}

func (s *Server) consoleMatrixApply(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "deployment.settings.write") {
		return
	}
	if s.matrix == nil {
		data := s.newMatrixStatusData(ctx)
		data.Error = i18n.FromContext(ctx).T("Matrix 控制面未启用，无法应用配置。")
		s.renderConsole(w, http.StatusServiceUnavailable, "console_matrix", data)
		return
	}
	extendMatrixWriteDeadline(w)
	result, applyErr := s.applyMatrix(ctx)
	if applyErr != nil {
		s.auditMatrix(ctx, r, state, "matrix.apply", "deployment", "matrix", "failure", map[string]any{"error": applyErr.Error()})
		data := s.newMatrixStatusData(ctx)
		data.Error = i18n.FromContext(ctx).T("Matrix 配置应用失败：") + applyErr.Error()
		s.renderConsole(w, http.StatusBadGateway, "console_matrix", data)
		return
	}
	s.auditMatrix(ctx, r, state, "matrix.apply", "deployment", "matrix", "success", map[string]any{
		"changed": result.Changed, "recreated": result.Recreated, "config_hash": result.ConfigHash,
	})
	data := s.newMatrixStatusData(ctx)
	data.Apply = &result
	data.Notice = i18n.FromContext(ctx).T("Matrix 配置已应用")
	s.renderConsole(w, http.StatusOK, "console_matrix", data)
}

func cleanMatrixServices(values []string) []string {
	seen := map[string]struct{}{}
	services := make([]string, 0, len(values))
	for _, value := range values {
		service := strings.TrimSpace(value)
		if service == "" || !matrixServiceAllowed(service) {
			continue
		}
		if _, ok := seen[service]; ok {
			continue
		}
		seen[service] = struct{}{}
		services = append(services, service)
	}
	return services
}

func (s *Server) consoleMatrixRestart(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "deployment.settings.write") {
		return
	}
	if s.matrix == nil {
		s.renderMatrixMessage(w, r, http.StatusServiceUnavailable, "Matrix 控制面未启用，无法重启服务。")
		return
	}
	services := cleanMatrixServices(r.PostForm["services"])
	if len(services) == 0 {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, "请选择至少一个允许重启的服务。")
		return
	}
	if err := s.restartMatrix(ctx, services); err != nil {
		s.auditMatrix(ctx, r, state, "matrix.restart", "deployment", "matrix", "failure", map[string]any{"services": services, "error": err.Error()})
		s.renderMatrixMessage(w, r, http.StatusBadGateway, "重启 Matrix 服务失败："+err.Error())
		return
	}
	s.auditMatrix(ctx, r, state, "matrix.restart", "deployment", "matrix", "success", map[string]any{"services": services})
	consoleRedirect(w, r, "/console/matrix", "Matrix 服务已重启")
}

func matrixPagination(r *http.Request) (int, int, error) {
	query := r.URL.Query()
	from := 0
	if raw := strings.TrimSpace(query.Get("from")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 0 {
			return 0, 0, errors.New("分页起点无效")
		}
		from = value
	}
	limit := matrixDefaultLimit
	if raw := strings.TrimSpace(query.Get("limit")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value <= 0 || value > matrixMaxLimit {
			return 0, 0, errors.New("每页数量无效")
		}
		limit = value
	}
	return from, limit, nil
}

func nextMatrixOffset(token string, fallback int) int {
	if value, err := strconv.Atoi(strings.TrimSpace(token)); err == nil && value > 0 {
		return value
	}
	return fallback
}

func matrixPageURL(base string, query url.Values, from, limit int) string {
	values := url.Values{}
	for key, entries := range query {
		if key != "from" && key != "limit" && key != "notice" {
			values[key] = entries
		}
	}
	values.Set("from", strconv.Itoa(from))
	values.Set("limit", strconv.Itoa(limit))
	return base + "?" + values.Encode()
}

func (s *Server) consoleMatrixUsers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleRequireView(w, r, state, "deployment.settings.read") {
		return
	}
	if s.matrix == nil {
		s.renderMatrixMessage(w, r, http.StatusServiceUnavailable, "Matrix 控制面未启用，无法读取用户。")
		return
	}
	from, limit, err := matrixPagination(r)
	if err != nil {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, err.Error())
		return
	}
	search := strings.TrimSpace(r.URL.Query().Get("search"))
	page, listErr := matrixCall(ctx, func(callCtx context.Context) (matrixctl.UserPage, error) {
		return s.matrix.Users(callCtx, search, from, limit)
	})
	data := matrixUsersData{
		consoleView: s.newConsoleView(ctx, "Matrix 用户", "matrix"),
		Search:      search, From: from, Limit: limit, Page: page,
	}
	if from > 0 {
		previous := from - limit
		if previous < 0 {
			previous = 0
		}
		data.PrevURL = matrixPageURL("/console/matrix/users", r.URL.Query(), previous, limit)
	}
	if page.NextToken != "" {
		next := nextMatrixOffset(page.NextToken, from+limit)
		if next > from {
			data.NextURL = matrixPageURL("/console/matrix/users", r.URL.Query(), next, limit)
		}
	}
	if listErr != nil {
		data.ListError = listErr.Error()
		s.renderConsole(w, http.StatusBadGateway, "console_matrix_users", data)
		return
	}
	s.renderConsole(w, http.StatusOK, "console_matrix_users", data)
}

func (s *Server) consoleMatrixDeactivate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "deployment.settings.write") {
		return
	}
	if s.matrix == nil {
		s.renderMatrixMessage(w, r, http.StatusServiceUnavailable, "Matrix 控制面未启用，无法停用用户。")
		return
	}
	userID := strings.TrimSpace(r.PostFormValue("user_id"))
	if userID == "" {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, "用户标识不能为空。")
		return
	}
	if strings.TrimSpace(r.PostFormValue("confirm")) != userID {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, "确认字段必须与用户标识完全一致。")
		return
	}
	erase := r.PostFormValue("erase") == "on" || r.PostFormValue("erase") == "true"
	if err := s.matrix.DeactivateUser(ctx, userID, erase); err != nil {
		s.auditMatrix(ctx, r, state, "matrix.user.deactivate", "matrix_user", userID, "failure", map[string]any{"erase": erase, "error": err.Error()})
		s.renderMatrixMessage(w, r, http.StatusBadGateway, "停用 Matrix 用户失败："+err.Error())
		return
	}
	s.auditMatrix(ctx, r, state, "matrix.user.deactivate", "matrix_user", userID, "success", map[string]any{"erase": erase})
	consoleRedirect(w, r, "/console/matrix/users", "Matrix 用户已停用")
}

func (s *Server) consoleMatrixRooms(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleRequireView(w, r, state, "deployment.settings.read") {
		return
	}
	if s.matrix == nil {
		s.renderMatrixMessage(w, r, http.StatusServiceUnavailable, "Matrix 控制面未启用，无法读取房间。")
		return
	}
	from, limit, err := matrixPagination(r)
	if err != nil {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, err.Error())
		return
	}
	search := strings.TrimSpace(r.URL.Query().Get("search"))
	page, listErr := matrixCall(ctx, func(callCtx context.Context) (matrixctl.RoomPage, error) {
		return s.matrix.Rooms(callCtx, search, from, limit)
	})
	data := matrixRoomsData{
		consoleView: s.newConsoleView(ctx, "Matrix 房间", "matrix"),
		Search:      search, From: from, Limit: limit, Page: page,
	}
	if from > 0 {
		previous := from - limit
		if previous < 0 {
			previous = 0
		}
		data.PrevURL = matrixPageURL("/console/matrix/rooms", r.URL.Query(), previous, limit)
	}
	if page.NextBatch != "" {
		next := nextMatrixOffset(page.NextBatch, from+limit)
		if next > from {
			data.NextURL = matrixPageURL("/console/matrix/rooms", r.URL.Query(), next, limit)
		}
	}
	if listErr != nil {
		data.ListError = listErr.Error()
		s.renderConsole(w, http.StatusBadGateway, "console_matrix_rooms", data)
		return
	}
	s.renderConsole(w, http.StatusOK, "console_matrix_rooms", data)
}

func (s *Server) consoleMatrixDeleteRoom(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "deployment.settings.write") {
		return
	}
	if s.matrix == nil {
		s.renderMatrixMessage(w, r, http.StatusServiceUnavailable, "Matrix 控制面未启用，无法删除房间。")
		return
	}
	roomID := strings.TrimSpace(r.PostFormValue("room_id"))
	if roomID == "" {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, "房间标识不能为空。")
		return
	}
	if strings.TrimSpace(r.PostFormValue("confirm")) != roomID {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, "确认字段必须与房间标识完全一致。")
		return
	}
	block := r.PostFormValue("block") == "on" || r.PostFormValue("block") == "true"
	purge := r.PostFormValue("purge") == "on" || r.PostFormValue("purge") == "true"
	if err := s.matrix.DeleteRoom(ctx, roomID, block, purge); err != nil {
		s.auditMatrix(ctx, r, state, "matrix.room.delete", "matrix_room", roomID, "failure", map[string]any{"block": block, "purge": purge, "error": err.Error()})
		s.renderMatrixMessage(w, r, http.StatusBadGateway, "删除 Matrix 房间失败："+err.Error())
		return
	}
	s.auditMatrix(ctx, r, state, "matrix.room.delete", "matrix_room", roomID, "success", map[string]any{"block": block, "purge": purge})
	consoleRedirect(w, r, "/console/matrix/rooms", "Matrix 房间已删除")
}

func (s *Server) consoleMatrixMedia(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleRequireView(w, r, state, "deployment.settings.read") {
		return
	}
	if s.matrix == nil {
		s.renderMatrixMessage(w, r, http.StatusServiceUnavailable, "Matrix 控制面未启用，无法读取媒体。")
		return
	}
	from, limit, err := matrixPagination(r)
	if err != nil {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, err.Error())
		return
	}
	serverName := strings.TrimSpace(r.URL.Query().Get("server"))
	page, listErr := matrixCall(ctx, func(callCtx context.Context) (matrixctl.MediaPage, error) {
		return s.matrix.Media(callCtx, serverName, from, limit)
	})
	data := matrixMediaData{
		consoleView: s.newConsoleView(ctx, "Matrix 媒体", "matrix"),
		ServerName:  serverName, From: from, Limit: limit, Page: page,
	}
	if from > 0 {
		previous := from - limit
		if previous < 0 {
			previous = 0
		}
		data.PrevURL = matrixPageURL("/console/matrix/media", r.URL.Query(), previous, limit)
	}
	if page.NextToken != "" {
		next := nextMatrixOffset(page.NextToken, from+limit)
		if next > from {
			data.NextURL = matrixPageURL("/console/matrix/media", r.URL.Query(), next, limit)
		}
	}
	if listErr != nil {
		data.ListError = listErr.Error()
		s.renderConsole(w, http.StatusBadGateway, "console_matrix_media", data)
		return
	}
	s.renderConsole(w, http.StatusOK, "console_matrix_media", data)
}

// parsePurgeBefore accepts an RFC3339 timestamp or a plain date. The cutoff
// must be in the past so an operator cannot accidentally purge all media.
func parsePurgeBefore(value string, now time.Time) (time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, errors.New("截止时间不能为空")
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		parsed, err = time.Parse("2006-01-02", value)
	}
	if err != nil {
		return time.Time{}, errors.New("截止时间必须是 RFC3339 时间或 YYYY-MM-DD 日期")
	}
	if parsed.After(now) {
		return time.Time{}, errors.New("截止时间必须早于当前时间")
	}
	return parsed.UTC(), nil
}

func (s *Server) consoleMatrixPurgeMedia(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "deployment.settings.write") {
		return
	}
	if s.matrix == nil {
		s.renderMatrixMessage(w, r, http.StatusServiceUnavailable, "Matrix 控制面未启用，无法清理媒体缓存。")
		return
	}
	if strings.TrimSpace(r.PostFormValue("confirm")) != "PURGE" {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, "请输入 PURGE 确认清理媒体缓存。")
		return
	}
	before, err := parsePurgeBefore(r.PostFormValue("before"), s.now())
	if err != nil {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, err.Error())
		return
	}
	deleted, purgeErr := s.matrix.PurgeMediaCache(ctx, before)
	detail := map[string]any{"before": before.Format(time.RFC3339), "deleted": deleted}
	if purgeErr != nil {
		detail["error"] = purgeErr.Error()
		s.auditMatrix(ctx, r, state, "matrix.media.purge", "deployment", "matrix-media", "failure", detail)
		s.renderMatrixMessage(w, r, http.StatusBadGateway, "清理 Matrix 媒体缓存失败："+purgeErr.Error())
		return
	}
	s.auditMatrix(ctx, r, state, "matrix.media.purge", "deployment", "matrix-media", "success", detail)
	consoleRedirect(w, r, "/console/matrix/media", "媒体缓存已清理")
}

func (s *Server) consoleMatrixLogs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleRequireView(w, r, state, "deployment.settings.read") {
		return
	}
	if s.matrix == nil {
		s.renderMatrixMessage(w, r, http.StatusServiceUnavailable, "Matrix 控制面未启用，无法读取服务日志。")
		return
	}
	service := strings.TrimSpace(r.URL.Query().Get("service"))
	if !matrixServiceAllowed(service) {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, "服务名无效。")
		return
	}
	tail := 200
	if raw := strings.TrimSpace(r.URL.Query().Get("tail")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value <= 0 || value > 100000 {
			s.renderMatrixMessage(w, r, http.StatusBadRequest, "日志行数必须是 1 到 100000 之间的整数。")
			return
		}
		tail = value
	}
	logs, logsErr := matrixCall(ctx, func(callCtx context.Context) (string, error) {
		return s.matrix.Logs(callCtx, service, tail)
	})
	data := matrixLogsData{
		consoleView: s.newConsoleView(ctx, "Matrix 日志", "matrix"),
		Service:     service,
		Tail:        tail,
		Logs:        logs,
		Services:    matrixServices,
	}
	if logsErr != nil {
		data.Error = i18n.FromContext(ctx).T("读取服务日志失败：") + logsErr.Error()
		s.renderConsole(w, http.StatusBadGateway, "console_matrix_logs", data)
		return
	}
	s.renderConsole(w, http.StatusOK, "console_matrix_logs", data)
}

func (s *Server) consoleMatrixServer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleRequireView(w, r, state, "deployment.settings.read") {
		return
	}
	data := matrixServerData{consoleView: s.newConsoleView(ctx, "Matrix 服务器", "matrix"), Available: s.matrix != nil}
	if s.matrix == nil {
		data.Error = i18n.FromContext(ctx).T("Matrix 控制面未启用，无法读取服务器版本。")
		s.renderConsole(w, http.StatusServiceUnavailable, "console_matrix_server", data)
		return
	}
	data.AdminEnabled = s.matrix.AdminEnabled()
	data.ServerName = s.matrix.ServerName()
	if !data.AdminEnabled {
		data.Error = i18n.FromContext(ctx).T("未配置 Synapse 管理 API 地址与令牌，无法读取服务器版本。")
		s.renderConsole(w, http.StatusOK, "console_matrix_server", data)
		return
	}
	version, err := matrixCall(ctx, func(callCtx context.Context) (matrixctl.ServerVersion, error) {
		return s.matrix.ServerVersion(callCtx)
	})
	if err != nil {
		data.Error = err.Error()
		s.renderConsole(w, http.StatusBadGateway, "console_matrix_server", data)
		return
	}
	data.Version = version
	s.renderConsole(w, http.StatusOK, "console_matrix_server", data)
}

// consoleBrandingGlobalSync writes the tenant's brand name, colour and logo to
// the deployment-wide environment and reconciles MAS. Policy and terms URIs
// are owned by the deployment branding form and stay untouched here.
func (s *Server) consoleBrandingGlobalSync(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "deployment.settings.write") {
		return
	}
	if s.cfg.EnvFile == "" {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, "当前进程未通过环境文件启动，无法写入全局品牌。")
		return
	}
	if s.matrix == nil {
		s.renderMatrixMessage(w, r, http.StatusServiceUnavailable, "Matrix 控制面未启用，无法应用全局品牌。")
		return
	}
	if strings.TrimSpace(r.PostFormValue("confirm")) != "APPLY" {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, "请输入 APPLY 确认同步全局品牌。")
		return
	}
	name := strings.TrimSpace(state.Tenant.BrandName)
	if name == "" || len(name) > 80 {
		s.renderMatrixMessage(w, r, http.StatusBadRequest, "租户品牌名称不能为空且不能超过 80 个字符。")
		return
	}
	updates := map[string]string{"ATRIUM_BRAND_NAME": name}
	if color := strings.TrimSpace(state.Tenant.BrandColor); color != "" {
		if !brandColorPattern.MatchString(color) {
			s.renderMatrixMessage(w, r, http.StatusBadRequest, "租户品牌颜色必须是 #rrggbb。")
			return
		}
		updates["ATRIUM_BRAND_PRIMARY_COLOR"] = color
	}
	if logo := strings.TrimSpace(state.Tenant.LogoData); logo != "" {
		if matrixValueUnsafe.MatchString(logo) {
			s.renderMatrixMessage(w, r, http.StatusBadRequest, "租户 Logo 数据包含不安全字符。")
			return
		}
		updates["ATRIUM_BRAND_LOGO_URI"] = logo
	}
	if err := mergeEnvAtomic(s.cfg.EnvFile, updates); err != nil {
		s.auditMatrix(ctx, r, state, "matrix.branding.sync", "deployment", "branding", "failure", map[string]any{"error": err.Error()})
		s.renderMatrixMessage(w, r, http.StatusInternalServerError, "写入全局品牌配置失败："+err.Error())
		return
	}
	extendMatrixWriteDeadline(w)
	result, applyErr := s.applyMatrix(ctx)
	detail := map[string]any{"brand_name": name, "brand_color": updates["ATRIUM_BRAND_PRIMARY_COLOR"]}
	if applyErr != nil {
		detail["error"] = applyErr.Error()
		s.auditMatrix(ctx, r, state, "matrix.branding.sync", "deployment", "branding", "failure", detail)
		s.renderBrandingError(w, r, "全局品牌已写入环境文件，但 Matrix 应用失败："+applyErr.Error())
		return
	}
	detail["changed"] = result.Changed
	detail["recreated"] = result.Recreated
	s.auditMatrix(ctx, r, state, "matrix.branding.sync", "deployment", "branding", "success", detail)
	consoleRedirect(w, r, "/console/branding", "全局品牌已同步并应用")
}

func (s *Server) renderBrandingError(w http.ResponseWriter, r *http.Request, message string) {
	data := s.newBrandingData(r.Context(), consoleFrom(r.Context()))
	data.Error = i18n.FromContext(r.Context()).T(message)
	s.renderConsole(w, http.StatusBadGateway, "console_branding", data)
}
