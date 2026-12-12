package httpapi

import (
	"net/http"
	"net/mail"
	"regexp"
	"strings"

	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
)

var brandColorPattern = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

type consoleBrandingData struct {
	consoleView
	BrandName    string
	BrandColor   string
	LogoData     string
	SupportEmail string
}

func (s *Server) consoleBranding(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleRequireView(w, r, state, "deployment.settings.read") {
		return
	}
	view := s.newConsoleView(ctx, "品牌", "branding")
	view.Notice = r.URL.Query().Get("notice")
	s.renderConsole(w, http.StatusOK, "console_branding", consoleBrandingData{
		consoleView: view, BrandName: state.Tenant.BrandName, BrandColor: state.Tenant.BrandColor,
		LogoData: state.Tenant.LogoData, SupportEmail: state.Tenant.SupportEmail,
	})
}

func (s *Server) consoleBrandingSave(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "deployment.settings.write") {
		return
	}
	brandName := strings.TrimSpace(r.PostFormValue("brand_name"))
	brandColor := strings.TrimSpace(r.PostFormValue("brand_color"))
	logoData := strings.TrimSpace(r.PostFormValue("logo_data"))
	supportEmail := strings.TrimSpace(r.PostFormValue("support_email"))
	if brandName == "" || len(brandName) > 80 {
		s.consoleForbidden(w, r, "品牌名称不能为空且不能超过 80 个字符")
		return
	}
	if brandColor != "" && !brandColorPattern.MatchString(brandColor) {
		s.consoleForbidden(w, r, "品牌颜色必须是 #rrggbb")
		return
	}
	if logoData != "" {
		if len(logoData) > 256*1024 || !strings.HasPrefix(logoData, "data:image/") {
			s.consoleForbidden(w, r, "Logo 必须是 256 KiB 以内的图片 data URI")
			return
		}
	}
	if supportEmail != "" {
		if _, err := mail.ParseAddress(supportEmail); err != nil {
			s.consoleForbidden(w, r, "支持邮箱格式不正确")
			return
		}
	}
	if err := s.st.UpdateTenantBranding(ctx, state.Tenant.ID, brandName, brandColor, logoData, supportEmail, s.now().UTC()); err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if err := s.st.InTx(ctx, func(tx *store.Store) error {
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "tenant.branding.updated", TargetType: "tenant", TargetID: state.Tenant.ID.String(), Outcome: "success",
		})
	}); err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/branding", "品牌设置已保存")
}
