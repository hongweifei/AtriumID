package httpapi

import (
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
	"github.com/atrium-platform/atrium/internal/platform/settings"
)

// ConfigData is the template contract of the runtime settings page. Every field group
// comes from settings.Groups(); secrets never carry their stored value, only Configured.
type ConfigData struct {
	consoleView
	Groups    []ConfigGroup
	Bootstrap ConfigBootstrap
	// RestartNote states that saving settings restarts the account server.
	RestartNote string
	Error       string
}

// ConfigGroup is one rendered group of runtime settings.
type ConfigGroup struct {
	Key        string
	Label      string
	Help       string
	Configured bool
	Open       bool
	Fields     []ConfigField
}

// ConfigField is one rendered setting. Input name is "setting.<Key>". For Secret fields
// Value is always empty and Configured reports whether a value is stored; a blank input
// keeps the stored value.
type ConfigField struct {
	Key         string
	Label       string
	Kind        string
	Placeholder string
	Help        string
	Secret      bool
	Configured  bool
	Value       string
	Options     []string
}

// ConfigBootstrap is read-only environment information that cannot be edited here.
type ConfigBootstrap struct {
	Issuer          string
	HTTPAddr        string
	DataDir         string
	DatabaseURL     string
	TLSCertFile     string
	TLSKeyFile      string
	EnvFile         string
	SecretsProvider string
}

// configPageData assembles the page data without touching templates, so tests can assert
// that secrets never reach the view.
func configPageData(values map[string]string) ConfigData {
	data := ConfigData{
		Groups:      make([]ConfigGroup, 0, 8),
		RestartNote: "保存后账号服务器将在数秒后自动重启，未提交的空白密钥保持原值。",
	}
	for index, group := range settings.Groups() {
		entry := ConfigGroup{Key: group.Key, Label: group.Label, Help: group.Help}
		for _, definition := range group.Definitions {
			stored := values[definition.Key]
			field := ConfigField{
				Key: definition.Key, Label: definition.Label, Kind: string(definition.Kind),
				Placeholder: definition.Placeholder, Help: definition.Help,
				Secret: definition.Secret, Options: definition.Options,
			}
			if definition.Secret {
				field.Configured = stored != ""
			} else {
				field.Value = stored
			}
			if field.Configured || field.Value != "" {
				entry.Configured = true
			}
			entry.Fields = append(entry.Fields, field)
		}
		// The everyday groups lead the page and stay open; optional integrations stay
		// folded until someone configures them.
		entry.Open = index < 4 || entry.Configured
		data.Groups = append(data.Groups, entry)
	}
	return data
}

func (s *Server) configBootstrapData() ConfigBootstrap {
	if s.cfg == nil {
		return ConfigBootstrap{}
	}
	data := ConfigBootstrap{
		HTTPAddr:        s.cfg.HTTPAddr,
		DataDir:         s.installationDataDir(),
		DatabaseURL:     maskDatabaseURL(s.cfg.DatabaseURL),
		TLSCertFile:     s.cfg.TLSCertFile,
		TLSKeyFile:      s.cfg.TLSKeyFile,
		EnvFile:         s.cfg.EnvFile,
		SecretsProvider: s.cfg.Secrets.Provider,
	}
	if s.cfg.Issuer != nil {
		data.Issuer = s.cfg.Issuer.String()
	}
	return data
}

// maskDatabaseURL hides the password of a DSN before it reaches HTML.
func maskDatabaseURL(raw string) string {
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return "已配置"
	}
	if parsed.User != nil {
		if _, hasPassword := parsed.User.Password(); hasPassword {
			username := url.User(parsed.User.Username()).String()
			parsed.User = nil
			rest := parsed.String()
			if schemeEnd := strings.Index(rest, "://"); schemeEnd >= 0 {
				return rest[:schemeEnd+3] + username + ":***@" + rest[schemeEnd+3:]
			}
			return "已配置"
		}
	}
	return parsed.String()
}

func (s *Server) consoleConfig(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleRequireView(w, r, state, "deployment.settings.read") {
		return
	}
	values, err := s.settings.Load(ctx)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	data := configPageData(values)
	data.Bootstrap = s.configBootstrapData()
	data.consoleView = s.newConsoleView(ctx, "应用配置", "config")
	data.consoleView.Notice = i18n.FromContext(ctx).T(r.URL.Query().Get("notice"))
	s.renderConsole(w, http.StatusOK, "console_config", data)
}

func (s *Server) consoleConfigSave(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "deployment.settings.write") {
		return
	}
	values := make(map[string]string)
	for _, definition := range settings.Definitions() {
		if submitted, ok := r.PostForm[configFieldName(definition.Key)]; ok {
			value := ""
			if len(submitted) > 0 {
				value = submitted[0]
			}
			values[definition.Key] = value
		}
	}
	if len(values) == 0 {
		s.renderConfigError(w, r, http.StatusBadRequest, "没有可保存的配置项。")
		return
	}
	// Validate, stage the environment mirror and only then commit both, so a rejected
	// submission leaves neither the database nor the mirror changed.
	resolved, err := s.settings.Resolve(ctx, values)
	if err != nil {
		s.renderConfigError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	// Only definitions flagged as deployment mirrors are written to the environment
	// file; external Matrix and mail tooling still reads them. The database remains
	// authoritative for the process.
	envUpdates := make(map[string]string, len(resolved))
	for key, value := range resolved {
		definition, _ := settings.Lookup(key)
		if definition.Mirror {
			envUpdates[definition.Env] = value
		}
	}
	commit, abort := func() error { return nil }, func() {}
	if s.cfg.EnvFile != "" {
		commit, abort, err = stageEnvMerge(s.cfg.EnvFile, envUpdates)
		if err != nil {
			s.renderConfigError(w, r, http.StatusInternalServerError, "写入环境镜像失败："+err.Error())
			return
		}
	}
	if _, err := s.settings.Save(ctx, values, state.User.ID.String()); err != nil {
		abort()
		s.renderConfigError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	if err := commit(); err != nil {
		s.log.ErrorContext(ctx, "commit runtime settings mirror", "error", err)
		s.renderConfigError(w, r, http.StatusInternalServerError, "配置已写入数据库，但提交环境镜像失败："+err.Error())
		return
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if err := s.st.InTx(ctx, func(tx *store.Store) error {
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "runtime.settings.updated", TargetType: "deployment", TargetID: "runtime-settings",
			Outcome: "success", Detail: map[string]any{"keys": keys},
		})
	}); err != nil {
		s.log.WarnContext(ctx, "record runtime settings audit", "error", err)
	}
	s.scheduleRestart()
	consoleRedirect(w, r, "/console/config", "应用配置已保存，服务将在数秒后重启")
}

func (s *Server) renderConfigError(w http.ResponseWriter, r *http.Request, status int, message string) {
	ctx := r.Context()
	values, err := s.settings.Load(ctx)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	data := configPageData(values)
	data.Bootstrap = s.configBootstrapData()
	data.consoleView = s.newConsoleView(ctx, "应用配置", "config")
	data.Error = i18n.FromContext(ctx).T(message)
	s.renderConsole(w, status, "console_config", data)
}

// configFieldName is the form input name of one runtime setting.
func configFieldName(key string) string {
	return "setting." + key
}
