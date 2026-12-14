package settings

// Kind is the validation and input kind of one runtime setting.
type Kind string

const (
	KindString   Kind = "string"
	KindInt      Kind = "int"
	KindBool     Kind = "bool"
	KindDuration Kind = "duration"
	KindURL      Kind = "url"
	KindEmail    Kind = "email"
	KindList     Kind = "list"
)

// Definition describes one database-backed runtime setting. Key is stable and is the
// app_setting primary key; Env is the environment variable consumers already read.
type Definition struct {
	Key         string
	Env         string
	Group       string
	Label       string
	Kind        Kind
	Secret      bool
	Placeholder string
	Help        string
	Options     []string
}

// Group is one ordered group of definitions for the console.
type Group struct {
	Key         string
	Label       string
	Help        string
	Definitions []Definition
}

// Group keys in console order.
const (
	GroupSMTP     = "smtp"
	GroupMatrix   = "matrix"
	GroupSocial   = "social"
	GroupUpstream = "upstream"
	GroupSecurity = "security"
	GroupPassword = "password"
	GroupSession  = "session"
)

var groupOrder = []struct{ key, label, help string }{
	{GroupSMTP, "邮件告警", "用于发送安全告警与账号邮件的 SMTP 账号；主机留空即关闭邮件。"},
	{GroupMatrix, "Matrix 融合", "账号服务器连接 Matrix 消息服务的地址与凭据。"},
	{GroupSocial, "第三方登录", "GitHub、QQ 与微信登录的应用凭据；客户端 ID 与密钥必须同时配置。"},
	{GroupUpstream, "外部身份提供者", "通用 OIDC 上游提供者；签发者留空即关闭。"},
	{GroupSecurity, "审计与登录防护", "审计日志保留期与登录失败锁定策略。"},
	{GroupPassword, "口令策略", "租户的默认口令强度与有效期。"},
	{GroupSession, "会话与令牌", "浏览器会话与各类令牌的生命周期。"},
}

var catalog = []Definition{
	// SMTP
	{Key: "smtp.host", Env: "ATRIUM_SMTP_HOST", Group: GroupSMTP, Label: "SMTP 主机", Kind: KindString, Placeholder: "smtp.example.com"},
	{Key: "smtp.port", Env: "ATRIUM_SMTP_PORT", Group: GroupSMTP, Label: "端口", Kind: KindInt, Placeholder: "587"},
	{Key: "smtp.tls", Env: "ATRIUM_SMTP_TLS", Group: GroupSMTP, Label: "TLS 模式", Kind: KindString, Placeholder: "starttls",
		Options: []string{"starttls", "tls", "plain"}},
	{Key: "smtp.username", Env: "ATRIUM_SMTP_USERNAME", Group: GroupSMTP, Label: "用户名", Kind: KindString},
	{Key: "smtp.password", Env: "ATRIUM_SMTP_PASSWORD", Group: GroupSMTP, Label: "密码", Kind: KindString, Secret: true,
		Help: "留空表示保持当前密码不变。"},
	{Key: "smtp.from", Env: "ATRIUM_SMTP_FROM", Group: GroupSMTP, Label: "发件人", Kind: KindEmail, Placeholder: "noreply@example.com"},
	{Key: "smtp.recipients", Env: "ATRIUM_SMTP_TO", Group: GroupSMTP, Label: "告警收件人", Kind: KindList,
		Placeholder: "ops@example.com,security@example.com", Help: "逗号分隔的邮箱地址。"},
	{Key: "smtp.timeout", Env: "ATRIUM_SMTP_TIMEOUT", Group: GroupSMTP, Label: "发送超时", Kind: KindDuration, Placeholder: "10s"},

	// Matrix
	{Key: "matrix.server_name", Env: "ATRIUM_MATRIX_SERVER_NAME", Group: GroupMatrix, Label: "消息服务名称", Kind: KindString, Placeholder: "matrix.example.com"},
	{Key: "matrix.homeserver_url", Env: "ATRIUM_MATRIX_HOMESERVER_URL", Group: GroupMatrix, Label: "Homeserver 地址", Kind: KindURL, Placeholder: "https://matrix.example.com"},
	{Key: "matrix.admin_url", Env: "ATRIUM_MATRIX_ADMIN_URL", Group: GroupMatrix, Label: "管理 API 地址", Kind: KindURL, Placeholder: "http://synapse:8008"},
	{Key: "matrix.as_token", Env: "ATRIUM_MATRIX_AS_TOKEN", Group: GroupMatrix, Label: "应用服务令牌", Kind: KindString, Secret: true,
		Help: "留空表示保持当前令牌不变。"},
	{Key: "matrix.hs_token", Env: "ATRIUM_MATRIX_HS_TOKEN", Group: GroupMatrix, Label: "Homeserver 令牌", Kind: KindString, Secret: true,
		Help: "留空表示保持当前令牌不变。"},
	{Key: "matrix.admin_token", Env: "ATRIUM_MATRIX_ADMIN_TOKEN", Group: GroupMatrix, Label: "管理令牌", Kind: KindString, Secret: true,
		Help: "留空表示保持当前令牌不变。"},
	{Key: "matrix.redirect_uri", Env: "ATRIUM_MATRIX_REDIRECT_URI", Group: GroupMatrix, Label: "OIDC 回调地址", Kind: KindURL,
		Placeholder: "https://matrix.example.com/upstream/callback/..."},
	{Key: "matrix.backchannel_uri", Env: "ATRIUM_MATRIX_BACKCHANNEL_URI", Group: GroupMatrix, Label: "后通道登出地址", Kind: KindURL,
		Placeholder: "https://matrix.example.com/oidc/backchannel-logout"},

	// Social login
	{Key: "github.client_id", Env: "ATRIUM_GITHUB_CLIENT_ID", Group: GroupSocial, Label: "GitHub 客户端 ID", Kind: KindString},
	{Key: "github.client_secret", Env: "ATRIUM_GITHUB_CLIENT_SECRET", Group: GroupSocial, Label: "GitHub 客户端密钥", Kind: KindString, Secret: true,
		Help: "留空表示保持当前密钥不变。"},
	{Key: "github.redirect_uri", Env: "ATRIUM_GITHUB_REDIRECT_URI", Group: GroupSocial, Label: "GitHub 回调地址", Kind: KindURL,
		Placeholder: "https://id.example.com/upstream/github/callback"},
	{Key: "qq.app_id", Env: "ATRIUM_QQ_APP_ID", Group: GroupSocial, Label: "QQ App ID", Kind: KindString},
	{Key: "qq.app_key", Env: "ATRIUM_QQ_APP_KEY", Group: GroupSocial, Label: "QQ App Key", Kind: KindString, Secret: true,
		Help: "留空表示保持当前密钥不变。"},
	{Key: "qq.redirect_uri", Env: "ATRIUM_QQ_REDIRECT_URI", Group: GroupSocial, Label: "QQ 回调地址", Kind: KindURL,
		Placeholder: "https://id.example.com/upstream/qq/callback"},
	{Key: "wechat.app_id", Env: "ATRIUM_WECHAT_APP_ID", Group: GroupSocial, Label: "微信 App ID", Kind: KindString},
	{Key: "wechat.app_secret", Env: "ATRIUM_WECHAT_APP_SECRET", Group: GroupSocial, Label: "微信 App Secret", Kind: KindString, Secret: true,
		Help: "留空表示保持当前密钥不变。"},
	{Key: "wechat.redirect_uri", Env: "ATRIUM_WECHAT_REDIRECT_URI", Group: GroupSocial, Label: "微信回调地址", Kind: KindURL,
		Placeholder: "https://id.example.com/upstream/wechat/callback"},

	// External OIDC provider
	{Key: "upstream.issuer", Env: "ATRIUM_UPSTREAM_ISSUER", Group: GroupUpstream, Label: "签发者", Kind: KindURL, Placeholder: "https://accounts.example.com"},
	{Key: "upstream.client_id", Env: "ATRIUM_UPSTREAM_CLIENT_ID", Group: GroupUpstream, Label: "客户端 ID", Kind: KindString},
	{Key: "upstream.client_secret", Env: "ATRIUM_UPSTREAM_CLIENT_SECRET", Group: GroupUpstream, Label: "客户端密钥", Kind: KindString, Secret: true,
		Help: "留空表示保持当前密钥不变。"},
	{Key: "upstream.redirect_uri", Env: "ATRIUM_UPSTREAM_REDIRECT_URI", Group: GroupUpstream, Label: "回调地址", Kind: KindURL,
		Placeholder: "https://id.example.com/upstream/oidc/callback"},
	{Key: "upstream.name", Env: "ATRIUM_UPSTREAM_NAME", Group: GroupUpstream, Label: "显示名称", Kind: KindString, Placeholder: "统一身份"},

	// Audit and login protection
	{Key: "audit.retention", Env: "ATRIUM_AUDIT_RETENTION", Group: GroupSecurity, Label: "审计保留期", Kind: KindDuration, Placeholder: "8760h",
		Help: "0 表示永久保留。"},
	{Key: "security.login_failure_threshold", Env: "ATRIUM_LOGIN_FAILURE_THRESHOLD", Group: GroupSecurity, Label: "登录失败阈值", Kind: KindInt, Placeholder: "5"},
	{Key: "security.login_lock_duration", Env: "ATRIUM_LOGIN_LOCK_DURATION", Group: GroupSecurity, Label: "锁定时长", Kind: KindDuration, Placeholder: "15m"},

	// Password policy
	{Key: "password.min_length", Env: "ATRIUM_PASSWORD_MIN_LENGTH", Group: GroupPassword, Label: "最小长度", Kind: KindInt, Placeholder: "12"},
	{Key: "password.max_length", Env: "ATRIUM_PASSWORD_MAX_LENGTH", Group: GroupPassword, Label: "最大长度", Kind: KindInt, Placeholder: "256"},
	{Key: "password.min_classes", Env: "ATRIUM_PASSWORD_MIN_CLASSES", Group: GroupPassword, Label: "最少字符类别", Kind: KindInt, Placeholder: "3"},
	{Key: "password.max_age", Env: "ATRIUM_PASSWORD_MAX_AGE", Group: GroupPassword, Label: "最长有效期", Kind: KindDuration, Placeholder: "4320h",
		Help: "0 表示不过期。"},
	{Key: "password.reuse_depth", Env: "ATRIUM_PASSWORD_REUSE_DEPTH", Group: GroupPassword, Label: "禁止重用深度", Kind: KindInt, Placeholder: "5"},

	// Sessions and tokens
	{Key: "session.idle_ttl", Env: "ATRIUM_SESSION_IDLE_TTL", Group: GroupSession, Label: "会话空闲超时", Kind: KindDuration, Placeholder: "30m"},
	{Key: "session.absolute_ttl", Env: "ATRIUM_SESSION_ABSOLUTE_TTL", Group: GroupSession, Label: "会话绝对超时", Kind: KindDuration, Placeholder: "12h"},
	{Key: "token.access_ttl", Env: "ATRIUM_ACCESS_TOKEN_TTL", Group: GroupSession, Label: "访问令牌有效期", Kind: KindDuration, Placeholder: "15m"},
	{Key: "token.id_ttl", Env: "ATRIUM_ID_TOKEN_TTL", Group: GroupSession, Label: "ID 令牌有效期", Kind: KindDuration, Placeholder: "15m"},
	{Key: "token.refresh_ttl", Env: "ATRIUM_REFRESH_TOKEN_TTL", Group: GroupSession, Label: "刷新令牌有效期", Kind: KindDuration, Placeholder: "720h"},
}

var (
	byKey = make(map[string]Definition, len(catalog))
	byEnv = make(map[string]Definition, len(catalog))
)

func init() {
	for _, definition := range catalog {
		byKey[definition.Key] = definition
		byEnv[definition.Env] = definition
	}
}

// Definitions returns the catalogue in console order.
func Definitions() []Definition {
	out := make([]Definition, len(catalog))
	copy(out, catalog)
	return out
}

// Groups returns every group with its definitions in console order.
func Groups() []Group {
	groups := make([]Group, 0, len(groupOrder))
	for _, group := range groupOrder {
		entry := Group{Key: group.key, Label: group.label, Help: group.help}
		for _, definition := range catalog {
			if definition.Group == group.key {
				entry.Definitions = append(entry.Definitions, definition)
			}
		}
		groups = append(groups, entry)
	}
	return groups
}

// Lookup returns the definition of a stable key.
func Lookup(key string) (Definition, bool) {
	definition, ok := byKey[key]
	return definition, ok
}

// LookupEnv returns the definition of an environment variable.
func LookupEnv(env string) (Definition, bool) {
	definition, ok := byEnv[env]
	return definition, ok
}
