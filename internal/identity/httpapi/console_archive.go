package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

type consoleArchiveData struct {
	consoleView
	Enabled   bool
	Reason    string
	ActorType string
	ActorID   string
	UpdatedAt *time.Time
}

func (s *Server) consoleArchive(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleRequireView(w, r, state, "archive.legal_hold.manage") {
		return
	}
	data := consoleArchiveData{consoleView: s.newConsoleView(ctx, "归档法律保留", "archive")}
	data.Notice = i18n.FromContext(ctx).T(r.URL.Query().Get("notice"))
	hold, err := s.st.ArchiveLegalHold(ctx, state.Tenant.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if hold != nil {
		data.Enabled = hold.Enabled
		data.Reason = hold.Reason
		data.ActorType = hold.ActorType
		data.ActorID = hold.ActorID
		data.UpdatedAt = &hold.UpdatedAt
	}
	s.renderConsole(w, http.StatusOK, "console_archive", data)
}

func (s *Server) consoleArchiveLegalHold(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "archive.legal_hold.manage") {
		return
	}
	enabled, err := strconv.ParseBool(r.PostFormValue("enabled"))
	if err != nil {
		s.consoleFormRejected(w, r, "法律保留操作无效")
		return
	}
	reason := strings.TrimSpace(r.PostFormValue("reason"))
	if reason == "" || len(reason) > 500 {
		s.consoleFormRejected(w, r, "原因不能为空且不能超过 500 个字符")
		return
	}
	if _, err := s.saveArchiveLegalHold(ctx, r, state.Tenant.ID, enabled, reason, "user", state.User.ID.String()); err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	notice := "法律保留已解除"
	if enabled {
		notice = "法律保留已启用"
	}
	consoleRedirect(w, r, "/console/archive", notice)
}
