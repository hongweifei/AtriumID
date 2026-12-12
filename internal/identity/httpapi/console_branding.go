package httpapi

import (
	"encoding/base64"
	"io"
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
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "无法读取上传文件")
		return
	}
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "deployment.settings.write") {
		return
	}
	brandName := strings.TrimSpace(r.PostFormValue("brand_name"))
	brandColor := strings.TrimSpace(r.PostFormValue("brand_color"))
	logoData := state.Tenant.LogoData
	if r.PostFormValue("remove_logo") == "on" {
		logoData = ""
	}
	if file, header, err := r.FormFile("logo"); err == nil {
		defer file.Close()
		if header.Size > 256*1024 {
			s.consoleForbidden(w, r, "Logo 不能超过 256 KiB")
			return
		}
		raw, err := io.ReadAll(io.LimitReader(file, 256*1024+1))
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		contentType := http.DetectContentType(raw)
		switch contentType {
		case "image/png", "image/jpeg", "image/webp", "image/gif":
		default:
			s.consoleForbidden(w, r, "Logo 只支持 PNG、JPEG、WebP 或 GIF")
			return
		}
		logoData = "data:" + contentType + ";base64," + base64.StdEncoding.EncodeToString(raw)
	} else if err != http.ErrMissingFile {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "无法读取上传文件")
		return
	}
	supportEmail := strings.TrimSpace(r.PostFormValue("support_email"))
	if brandName == "" || len(brandName) > 80 {
		s.consoleForbidden(w, r, "品牌名称不能为空且不能超过 80 个字符")
		return
	}
	if brandColor != "" && !brandColorPattern.MatchString(brandColor) {
		s.consoleForbidden(w, r, "品牌颜色必须是 #rrggbb")
		return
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
