package httpapi

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/mail"
	"regexp"
	"strings"

	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

var brandColorPattern = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

type consoleBrandingData struct {
	consoleView
	BrandName    string
	BrandColor   string
	LogoData     string
	SupportEmail string
	TenantLocale string
	Locales      []i18n.Locale
	// Global brand synchronisation is a separate, explicit action.
	GlobalAvailable      bool
	GlobalDisabledReason string
	GlobalName           string
	GlobalColor          string
}

// setGlobalBrand prepares the explicit tenant-to-deployment branding action.
// MAS also accepts logo/policy/terms URIs, but tenant branding has no URI
// fields, so those environment values are left unchanged.
func (d *consoleBrandingData) setGlobalBrand(s *Server) {
	d.GlobalName = d.BrandName
	d.GlobalColor = d.BrandColor
	switch {
	case s.cfg.EnvFile == "":
		d.GlobalDisabledReason = "当前进程未通过环境文件启动"
	case s.matrix == nil:
		d.GlobalDisabledReason = "Matrix 控制面未启用"
	default:
		d.GlobalAvailable = true
	}
}

func (s *Server) newBrandingData(ctx context.Context, state *consoleContext) consoleBrandingData {
	data := consoleBrandingData{
		consoleView:  s.newConsoleView(ctx, "品牌", "branding"),
		BrandName:    state.Tenant.BrandName,
		BrandColor:   state.Tenant.BrandColor,
		LogoData:     state.Tenant.LogoData,
		SupportEmail: state.Tenant.SupportEmail,
		TenantLocale: state.Tenant.Locale,
		Locales:      s.supportedLocales(),
	}
	data.setGlobalBrand(s)
	return data
}

func (s *Server) consoleBranding(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleRequireView(w, r, state, "deployment.settings.read") {
		return
	}
	data := s.newBrandingData(ctx, state)
	data.Notice = i18n.FromContext(ctx).T(r.URL.Query().Get("notice"))
	s.renderConsole(w, http.StatusOK, "console_branding", data)
}

func (s *Server) consoleBrandingSave(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := r.ParseMultipartForm(maxLogoUploadBytes); err != nil {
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
		if header.Size > maxLogoUploadBytes {
			s.consoleFormRejected(w, r, "Logo 上传文件不能超过 10 MiB")
			return
		}
		raw, err := io.ReadAll(io.LimitReader(file, maxLogoUploadBytes+1))
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		normalized, contentType, err := normalizeLogo(raw)
		if err != nil {
			if err == errLogoTooManyPixels {
				s.consoleFormRejected(w, r, "Logo 像素尺寸超过限制（最多 1600 万像素）")
				return
			}
			if err == errLogoTooLarge {
				s.consoleFormRejected(w, r, "Logo 压缩后仍超过 256 KiB")
				return
			}
			s.consoleFormRejected(w, r, "Logo 不是支持的图片文件")
			return
		}
		logoData = "data:" + contentType + ";base64," + base64.StdEncoding.EncodeToString(normalized)
	} else if err != http.ErrMissingFile {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "无法读取上传文件")
		return
	}
	supportEmail := strings.TrimSpace(r.PostFormValue("support_email"))
	locale := strings.TrimSpace(r.PostFormValue("locale"))
	if !s.i18n.Bundle.Supports(locale) {
		s.consoleFormRejected(w, r, "默认语言无效")
		return
	}
	if brandName == "" || len(brandName) > 80 {
		s.consoleFormRejected(w, r, "品牌名称不能为空且不能超过 80 个字符")
		return
	}
	if brandColor != "" && !brandColorPattern.MatchString(brandColor) {
		s.consoleFormRejected(w, r, "品牌颜色必须是 #rrggbb")
		return
	}
	if supportEmail != "" {
		if _, err := mail.ParseAddress(supportEmail); err != nil {
			s.consoleFormRejected(w, r, "支持邮箱格式不正确")
			return
		}
	}
	if err := s.st.UpdateTenantBranding(ctx, state.Tenant.ID, brandName, brandColor, logoData, supportEmail, locale, s.now().UTC()); err != nil {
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
