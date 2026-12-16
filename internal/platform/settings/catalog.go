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
	KindCIDRList Kind = "cidr_list"
	KindOrigins  Kind = "origins"
)

// Definition describes one database-backed runtime setting. Key is stable and is the
// app_setting primary key; Env is the canonical environment name used when seeding a new
// installation and, for Mirror definitions, the environment file consumed by external
// deployment tools. Mirror is documentation for that boundary, not a second source of
// truth: the database always wins at runtime.
type Definition struct {
	Key         string
	Env         string
	Group       string
	Label       string
	Kind        Kind
	Secret      bool
	Mirror      bool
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
	GroupSMTP      = "smtp"
	GroupMatrix    = "matrix"
	GroupSocial    = "social"
	GroupUpstream  = "upstream"
	GroupSecurity  = "security"
	GroupPassword  = "password"
	GroupSession   = "session"
	GroupRateLimit = "rate_limit"
	GroupWebAuthn  = "webauthn"
	GroupGeneral   = "general"
	GroupArchive   = "archive"
	GroupSync      = "sync"
	GroupJML       = "jml"
	GroupAlert     = "alert"
)

// groupOrder lists the groups from everyday administration to optional integrations, so
// the settings page opens with what an operator usually changes.
var groupOrder = []struct{ key, label, help string }{
	{GroupSMTP, "邮件与告警邮件", "用于发送安全告警与账号邮件的 SMTP 账号；主机留空即关闭邮件。"},
	{GroupGeneral, "注册与界面", "默认注册租户与界面语言。"},
	{GroupPassword, "口令策略", "租户的默认口令强度与有效期。"},
	{GroupSession, "会话与令牌", "浏览器会话、授权码与各类令牌的生命周期。"},
	{GroupSecurity, "审计、登录与网络防护", "审计日志保留期、登录失败锁定、邮箱关联策略与反向代理来源。"},
	{GroupRateLimit, "访问频率限制", "固定窗口内各接口的请求上限，所有账号服务器节点共享。"},
	{GroupArchive, "归档保留", "归档消息的保留与清理期限。"},
	{GroupWebAuthn, "通行密钥", "WebAuthn 依赖方标识、显示名称与允许的来源。"},
	{GroupMatrix, "Matrix 融合", "账号服务器连接 Matrix 消息服务的地址、账号与应用服务凭据。"},
	{GroupSocial, "第三方登录", "GitHub、QQ 与微信登录的应用凭据；客户端 ID 与密钥必须同时配置。"},
	{GroupUpstream, "外部身份提供者", "通用 OIDC 上游提供者；签发者留空即关闭。"},
	{GroupSync, "同步服务", "Matrix 变更流消费者的批大小、轮询与重放限制。"},
	{GroupJML, "离职同步", "JML 请求的重放窗口。"},
	{GroupAlert, "安全告警", "安全事件 webhook 的地址、密钥与超时。"},
}

var catalog = []Definition{
	// SMTP
	{Key: "smtp.host", Env: "ATRIUM_SMTP_HOST", Group: GroupSMTP, Label: "SMTP 主机", Kind: KindString, Mirror: true, Placeholder: "smtp.example.com",
		Help: "邮件服务商提供的发信服务器地址，例如企业邮箱的 smtp.exmail.qq.com；留空即关闭邮件功能。"},
	{Key: "smtp.port", Env: "ATRIUM_SMTP_PORT", Group: GroupSMTP, Label: "端口", Kind: KindInt, Mirror: true, Placeholder: "587",
		Help: "常见值：587 配合 STARTTLS，465 配合 TLS 直连。"},
	{Key: "smtp.tls", Env: "ATRIUM_SMTP_TLS", Group: GroupSMTP, Label: "TLS 模式", Kind: KindString, Mirror: true, Placeholder: "starttls",
		Options: []string{"starttls", "tls", "plain"}, Help: "587 端口一般选 STARTTLS，465 端口选 TLS 直连；明文只用于本机调试。"},
	{Key: "smtp.username", Env: "ATRIUM_SMTP_USERNAME", Group: GroupSMTP, Label: "用户名", Kind: KindString, Mirror: true,
		Help: "发信账号，通常就是完整邮箱地址。"},
	{Key: "smtp.password", Env: "ATRIUM_SMTP_PASSWORD", Group: GroupSMTP, Label: "密码", Kind: KindString, Secret: true, Mirror: true,
		Help: "留空表示保持当前密码不变。"},
	{Key: "smtp.from", Env: "ATRIUM_SMTP_FROM", Group: GroupSMTP, Label: "发件人", Kind: KindEmail, Mirror: true, Placeholder: "noreply@example.com",
		Help: "收件人看到的发件地址，通常与用户名相同。"},
	{Key: "smtp.recipients", Env: "ATRIUM_SMTP_TO", Group: GroupSMTP, Label: "告警收件人", Kind: KindList, Mirror: true,
		Placeholder: "ops@example.com,security@example.com", Help: "逗号分隔的邮箱地址。"},
	{Key: "smtp.timeout", Env: "ATRIUM_SMTP_TIMEOUT", Group: GroupSMTP, Label: "发送超时", Kind: KindDuration, Mirror: true, Placeholder: "10s"},

	// Matrix
	{Key: "matrix.server_name", Env: "ATRIUM_MATRIX_SERVER_NAME", Group: GroupMatrix, Label: "消息服务名称", Kind: KindString, Mirror: true, Placeholder: "matrix.example.com",
		Help: "Matrix 服务的域名（例如 example.com），用来拼接用户与房间地址。"},
	{Key: "matrix.homeserver_url", Env: "ATRIUM_MATRIX_HOMESERVER_URL", Group: GroupMatrix, Label: "Homeserver 地址", Kind: KindURL, Mirror: true, Placeholder: "https://matrix.example.com",
		Help: "Matrix 服务对外的访问地址，沟通时由它提供。"},
	{Key: "matrix.admin_url", Env: "ATRIUM_MATRIX_ADMIN_URL", Group: GroupMatrix, Label: "管理 API 地址", Kind: KindURL, Mirror: true, Placeholder: "http://synapse:8008",
		Help: "Matrix 服务的管理接口地址，用于同步服务开户、建房间等操作。"},
	{Key: "matrix.as_id", Env: "ATRIUM_MATRIX_AS_ID", Group: GroupMatrix, Label: "应用服务标识", Kind: KindString, Mirror: true, Placeholder: "atrium-sync",
		Help: "应用服务在 Matrix 配置里的名字，与下面的应用服务令牌配套。"},
	{Key: "matrix.as_token", Env: "ATRIUM_MATRIX_AS_TOKEN", Group: GroupMatrix, Label: "应用服务令牌", Kind: KindString, Secret: true, Mirror: true,
		Help: "留空表示保持当前令牌不变。"},
	{Key: "matrix.hs_token", Env: "ATRIUM_MATRIX_HS_TOKEN", Group: GroupMatrix, Label: "Homeserver 令牌", Kind: KindString, Secret: true, Mirror: true,
		Help: "留空表示保持当前令牌不变。"},
	{Key: "matrix.admin_token", Env: "ATRIUM_MATRIX_ADMIN_TOKEN", Group: GroupMatrix, Label: "管理令牌", Kind: KindString, Secret: true, Mirror: true,
		Help: "留空表示保持当前令牌不变。"},
	{Key: "matrix.sender_localpart", Env: "ATRIUM_MATRIX_SENDER_LOCALPART", Group: GroupMatrix, Label: "机器人本地名", Kind: KindString, Mirror: true, Placeholder: "atrium-bot",
		Help: "同步服务发消息时使用的机器人账号名。"},
	{Key: "matrix.user_localpart", Env: "ATRIUM_MATRIX_USER_LOCALPART", Group: GroupMatrix, Label: "用户本地名前缀", Kind: KindString, Mirror: true, Placeholder: "u_",
		Help: "给租户用户生成 Matrix 账号时使用的前缀，例如 u_。"},
	{Key: "matrix.alias_prefix", Env: "ATRIUM_MATRIX_ALIAS_PREFIX", Group: GroupMatrix, Label: "房间别名前缀", Kind: KindString, Mirror: true, Placeholder: "atrium-",
		Help: "新建房间时约定的别名前缀，通常不需要修改。"},
	{Key: "matrix.archiver_mxid", Env: "ATRIUM_MATRIX_ARCHIVER_MXID", Group: GroupMatrix, Label: "归档账号 MXID", Kind: KindString, Mirror: true,
		Placeholder: "@archive:matrix.example.com", Help: "归档消息时使用的账号（形如 @archive:example.com）。"},
	{Key: "matrix.redirect_uri", Env: "ATRIUM_MATRIX_REDIRECT_URI", Group: GroupMatrix, Label: "OIDC 回调地址", Kind: KindURL, Mirror: true,
		Placeholder: "https://matrix.example.com/upstream/callback/...", Help: "Matrix 登录完成后返回的地址，由 Matrix 服务提供。"},
	{Key: "matrix.backchannel_uri", Env: "ATRIUM_MATRIX_BACKCHANNEL_URI", Group: GroupMatrix, Label: "后通道登出地址", Kind: KindURL, Mirror: true,
		Placeholder: "https://matrix.example.com/oidc/backchannel-logout", Help: "用户在后台退出登录时通知 Matrix 的地址。"},
	{Key: "matrix.request_timeout", Env: "ATRIUM_MATRIX_REQUEST_TIMEOUT", Group: GroupMatrix, Label: "请求超时", Kind: KindDuration, Mirror: true, Placeholder: "20s"},

	// Social login
	{Key: "github.client_id", Env: "ATRIUM_GITHUB_CLIENT_ID", Group: GroupSocial, Label: "GitHub 客户端 ID", Kind: KindString},
	{Key: "github.client_secret", Env: "ATRIUM_GITHUB_CLIENT_SECRET", Group: GroupSocial, Label: "GitHub 客户端密钥", Kind: KindString, Secret: true,
		Help: "留空表示保持当前密钥不变。"},
	{Key: "github.redirect_uri", Env: "ATRIUM_GITHUB_REDIRECT_URI", Group: GroupSocial, Label: "GitHub 回调地址", Kind: KindURL,
		Placeholder: "https://id.example.com/upstream/github/callback"},
	{Key: "github.label", Env: "ATRIUM_GITHUB_LABEL", Group: GroupSocial, Label: "GitHub 显示名称", Kind: KindString, Placeholder: "GitHub"},
	{Key: "qq.app_id", Env: "ATRIUM_QQ_APP_ID", Group: GroupSocial, Label: "QQ App ID", Kind: KindString},
	{Key: "qq.app_key", Env: "ATRIUM_QQ_APP_KEY", Group: GroupSocial, Label: "QQ App Key", Kind: KindString, Secret: true,
		Help: "留空表示保持当前密钥不变。"},
	{Key: "qq.redirect_uri", Env: "ATRIUM_QQ_REDIRECT_URI", Group: GroupSocial, Label: "QQ 回调地址", Kind: KindURL,
		Placeholder: "https://id.example.com/upstream/qq/callback"},
	{Key: "qq.label", Env: "ATRIUM_QQ_LABEL", Group: GroupSocial, Label: "QQ 显示名称", Kind: KindString, Placeholder: "QQ"},
	{Key: "wechat.app_id", Env: "ATRIUM_WECHAT_APP_ID", Group: GroupSocial, Label: "微信 App ID", Kind: KindString},
	{Key: "wechat.app_secret", Env: "ATRIUM_WECHAT_APP_SECRET", Group: GroupSocial, Label: "微信 App Secret", Kind: KindString, Secret: true,
		Help: "留空表示保持当前密钥不变。"},
	{Key: "wechat.redirect_uri", Env: "ATRIUM_WECHAT_REDIRECT_URI", Group: GroupSocial, Label: "微信回调地址", Kind: KindURL,
		Placeholder: "https://id.example.com/upstream/wechat/callback"},
	{Key: "wechat.label", Env: "ATRIUM_WECHAT_LABEL", Group: GroupSocial, Label: "微信显示名称", Kind: KindString, Placeholder: "微信"},

	// External OIDC provider
	{Key: "upstream.issuer", Env: "ATRIUM_UPSTREAM_ISSUER", Group: GroupUpstream, Label: "签发者", Kind: KindURL, Placeholder: "https://accounts.example.com"},
	{Key: "upstream.client_id", Env: "ATRIUM_UPSTREAM_CLIENT_ID", Group: GroupUpstream, Label: "客户端 ID", Kind: KindString},
	{Key: "upstream.client_secret", Env: "ATRIUM_UPSTREAM_CLIENT_SECRET", Group: GroupUpstream, Label: "客户端密钥", Kind: KindString, Secret: true,
		Help: "留空表示保持当前密钥不变。"},
	{Key: "upstream.redirect_uri", Env: "ATRIUM_UPSTREAM_REDIRECT_URI", Group: GroupUpstream, Label: "回调地址", Kind: KindURL,
		Placeholder: "https://id.example.com/upstream/oidc/callback"},
	{Key: "upstream.name", Env: "ATRIUM_UPSTREAM_NAME", Group: GroupUpstream, Label: "显示名称", Kind: KindString, Placeholder: "统一身份"},

	// Audit, login protection and network trust
	{Key: "audit.retention", Env: "ATRIUM_AUDIT_RETENTION", Group: GroupSecurity, Label: "审计保留期", Kind: KindDuration, Placeholder: "8760h",
		Help: "0 表示永久保留。"},
	{Key: "security.login_failure_threshold", Env: "ATRIUM_LOGIN_FAILURE_THRESHOLD", Group: GroupSecurity, Label: "登录失败阈值", Kind: KindInt, Placeholder: "5",
		Help: "同一账号连续输错口令多少次后暂时锁定。"},
	{Key: "security.login_lock_duration", Env: "ATRIUM_LOGIN_LOCK_DURATION", Group: GroupSecurity, Label: "锁定时长", Kind: KindDuration, Placeholder: "15m",
		Help: "账号被锁定后需要等待的时间。"},
	{Key: "security.platform_email_link_policy", Env: "ATRIUM_PLATFORM_EMAIL_LINK_POLICY", Group: GroupSecurity,
		Label: "平台身份邮箱关联", Kind: KindString, Placeholder: "verified",
		Help:    "verified 表示邮箱验证后才关联平台身份；all 表示自动关联；manual 表示仅由管理员关联。",
		Options: []string{"all", "verified", "manual"}},
	{Key: "security.trusted_proxies", Env: "ATRIUM_TRUSTED_PROXIES", Group: GroupSecurity, Label: "可信反向代理", Kind: KindCIDRList,
		Placeholder: "10.0.0.0/8,127.0.0.1/32", Help: "逗号分隔的 CIDR；只有这些来源提供的客户端地址标头会被采信。"},
	{Key: "security.cors_origins", Env: "ATRIUM_CORS_ORIGINS", Group: GroupSecurity, Label: "跨域来源", Kind: KindOrigins,
		Placeholder: "https://app.example.com", Help: "逗号分隔的浏览器来源；回环地址允许使用 http。"},

	// Password policy
	{Key: "password.min_length", Env: "ATRIUM_PASSWORD_MIN_LENGTH", Group: GroupPassword, Label: "最小长度", Kind: KindInt, Placeholder: "12",
		Help: "口令至少需要多少位字符。"},
	{Key: "password.max_length", Env: "ATRIUM_PASSWORD_MAX_LENGTH", Group: GroupPassword, Label: "最大长度", Kind: KindInt, Placeholder: "256"},
	{Key: "password.min_classes", Env: "ATRIUM_PASSWORD_MIN_CLASSES", Group: GroupPassword, Label: "最少字符类别", Kind: KindInt, Placeholder: "3",
		Help: "至少包含几类字符：小写字母、大写字母、数字、符号。"},
	{Key: "password.max_age", Env: "ATRIUM_PASSWORD_MAX_AGE", Group: GroupPassword, Label: "最长有效期", Kind: KindDuration, Placeholder: "4320h",
		Help: "口令使用多久后必须修改，0 表示不过期。"},
	{Key: "password.reuse_depth", Env: "ATRIUM_PASSWORD_REUSE_DEPTH", Group: GroupPassword, Label: "禁止重用深度", Kind: KindInt, Placeholder: "5",
		Help: "修改口令时不能与最近几次用过的口令相同。"},

	// Sessions and tokens
	{Key: "session.idle_ttl", Env: "ATRIUM_SESSION_IDLE_TTL", Group: GroupSession, Label: "会话空闲超时", Kind: KindDuration, Placeholder: "30m",
		Help: "一段时间没有操作就自动退出登录。"},
	{Key: "session.absolute_ttl", Env: "ATRIUM_SESSION_ABSOLUTE_TTL", Group: GroupSession, Label: "会话绝对超时", Kind: KindDuration, Placeholder: "12h",
		Help: "无论是否操作，一次登录最长保持的时间。"},
	{Key: "token.access_ttl", Env: "ATRIUM_ACCESS_TOKEN_TTL", Group: GroupSession, Label: "访问令牌有效期", Kind: KindDuration, Placeholder: "15m"},
	{Key: "token.id_ttl", Env: "ATRIUM_ID_TOKEN_TTL", Group: GroupSession, Label: "ID 令牌有效期", Kind: KindDuration, Placeholder: "15m"},
	{Key: "token.refresh_ttl", Env: "ATRIUM_REFRESH_TOKEN_TTL", Group: GroupSession, Label: "刷新令牌有效期", Kind: KindDuration, Placeholder: "720h",
		Help: "应用可以凭刷新令牌保持登录的最长时间。"},
	{Key: "token.authorization_code_ttl", Env: "ATRIUM_AUTHORIZATION_CODE_TTL", Group: GroupSession, Label: "授权码有效期", Kind: KindDuration, Placeholder: "60s"},
	{Key: "token.auth_request_ttl", Env: "ATRIUM_AUTH_REQUEST_TTL", Group: GroupSession, Label: "授权请求有效期", Kind: KindDuration, Placeholder: "10m"},
	{Key: "token.clock_skew", Env: "ATRIUM_CLOCK_SKEW", Group: GroupSession, Label: "时钟偏移容忍", Kind: KindDuration, Placeholder: "5s"},
	{Key: "token.authorization_claims", Env: "ATRIUM_AUTHORIZATION_CLAIMS", Group: GroupSession, Label: "授权声明模式", Kind: KindString,
		Placeholder: "always", Help: "always 在每个 ID 令牌与 userinfo 中附加授权视图；scope 要求授予授权范围。",
		Options: []string{"always", "scope"}},

	// Rate limits
	{Key: "rate_limit.window", Env: "ATRIUM_RATE_LIMIT_WINDOW", Group: GroupRateLimit, Label: "统计窗口", Kind: KindDuration, Placeholder: "1m"},
	{Key: "rate_limit.login_ip", Env: "ATRIUM_RATE_LIMIT_LOGIN_IP", Group: GroupRateLimit, Label: "登录（按来源）", Kind: KindInt, Placeholder: "20"},
	{Key: "rate_limit.login_user", Env: "ATRIUM_RATE_LIMIT_LOGIN_USER", Group: GroupRateLimit, Label: "登录（按账号）", Kind: KindInt, Placeholder: "10"},
	{Key: "rate_limit.register", Env: "ATRIUM_RATE_LIMIT_REGISTER", Group: GroupRateLimit, Label: "注册（按来源）", Kind: KindInt, Placeholder: "5"},
	{Key: "rate_limit.forgot_ip", Env: "ATRIUM_RATE_LIMIT_FORGOT_IP", Group: GroupRateLimit, Label: "忘记密码（按来源）", Kind: KindInt, Placeholder: "5"},
	{Key: "rate_limit.forgot_email", Env: "ATRIUM_RATE_LIMIT_FORGOT_EMAIL", Group: GroupRateLimit, Label: "忘记密码（按邮箱）", Kind: KindInt, Placeholder: "3"},
	{Key: "rate_limit.token", Env: "ATRIUM_RATE_LIMIT_TOKEN", Group: GroupRateLimit, Label: "令牌端点（按客户端）", Kind: KindInt, Placeholder: "120"},
	{Key: "rate_limit.introspect", Env: "ATRIUM_RATE_LIMIT_INTROSPECT", Group: GroupRateLimit, Label: "内省端点（按客户端）", Kind: KindInt, Placeholder: "120"},
	{Key: "rate_limit.revoke", Env: "ATRIUM_RATE_LIMIT_REVOKE", Group: GroupRateLimit, Label: "撤销端点（按客户端）", Kind: KindInt, Placeholder: "60"},

	// WebAuthn
	{Key: "webauthn.rpid", Env: "ATRIUM_WEBAUTHN_RPID", Group: GroupWebAuthn, Label: "依赖方标识", Kind: KindString,
		Placeholder: "id.example.com", Help: "通行密钥绑定的域名；留空时使用账号服务域名，通常不需要修改。"},
	{Key: "webauthn.rp_name", Env: "ATRIUM_WEBAUTHN_RP_NAME", Group: GroupWebAuthn, Label: "显示名称", Kind: KindString, Placeholder: "Atrium",
		Help: "浏览器保存通行密钥时显示的名称。"},
	{Key: "webauthn.origins", Env: "ATRIUM_WEBAUTHN_ORIGINS", Group: GroupWebAuthn, Label: "额外来源", Kind: KindOrigins,
		Placeholder: "https://id.example.com", Help: "额外允许使用通行密钥的网站地址，逗号分隔；账号服务自己的来源始终包含，通常不需要填写。"},

	// Registration and interface
	{Key: "registration.tenant", Env: "ATRIUM_REGISTRATION_TENANT", Group: GroupGeneral, Label: "默认注册租户", Kind: KindString,
		Placeholder: "default", Help: "留空表示关闭公开注册。"},
	{Key: "default_locale", Env: "ATRIUM_DEFAULT_LOCALE", Group: GroupGeneral, Label: "默认语言", Kind: KindString,
		Placeholder: "zh-CN", Options: []string{"zh-CN", "en-US"}},

	// Archive retention
	{Key: "archive.purge_after", Env: "ATRIUM_ARCHIVE_PURGE_AFTER", Group: GroupArchive, Label: "归档后清理期限", Kind: KindDuration,
		Placeholder: "2160h", Help: "账号归档后经过该期限清除个人数据。"},
	{Key: "archive.message_retention", Env: "ATRIUM_ARCHIVE_MESSAGE_RETENTION", Group: GroupArchive, Label: "归档消息保留期", Kind: KindDuration,
		Placeholder: "0s", Help: "0 表示永久保留。"},

	// Sync service
	{Key: "sync.consumer", Env: "ATRIUM_SYNC_CONSUMER", Group: GroupSync, Label: "消费者名称", Kind: KindString, Placeholder: "matrix-sync"},
	{Key: "sync.batch", Env: "ATRIUM_SYNC_BATCH", Group: GroupSync, Label: "批大小", Kind: KindInt, Placeholder: "200",
		Help: "同步服务一次处理的事件数量。"},
	{Key: "sync.poll_interval", Env: "ATRIUM_SYNC_POLL_INTERVAL", Group: GroupSync, Label: "轮询间隔", Kind: KindDuration, Placeholder: "2s",
		Help: "同步服务多久检查一次新事件。"},
	{Key: "sync.event_timeout", Env: "ATRIUM_SYNC_EVENT_TIMEOUT", Group: GroupSync, Label: "事件处理超时", Kind: KindDuration, Placeholder: "30s"},
	{Key: "sync.replay_batch_limit", Env: "ATRIUM_SYNC_REPLAY_BATCH_LIMIT", Group: GroupSync, Label: "重放批上限", Kind: KindInt, Placeholder: "100",
		Help: "1 到 1000。"},

	// JML
	{Key: "jml.replay_window", Env: "ATRIUM_JML_REPLAY_WINDOW", Group: GroupJML, Label: "重放窗口", Kind: KindDuration, Placeholder: "5m",
		Help: "同一份入职、调岗、离职请求可以重复提交而仍被接受的时间范围。"},

	// Alert webhook
	{Key: "alert.webhook_url", Env: "ATRIUM_ALERT_WEBHOOK_URL", Group: GroupAlert, Label: "Webhook 地址", Kind: KindURL, Placeholder: "https://hooks.example.com/security",
		Help: "接收安全告警的 HTTPS 地址。"},
	{Key: "alert.webhook_secret", Env: "ATRIUM_ALERT_WEBHOOK_SECRET", Group: GroupAlert, Label: "Webhook 密钥", Kind: KindString, Secret: true,
		Help: "留空表示保持当前密钥不变。"},
	{Key: "alert.timeout", Env: "ATRIUM_ALERT_TIMEOUT", Group: GroupAlert, Label: "请求超时", Kind: KindDuration, Placeholder: "5s",
		Help: "推送告警的超时时间。"},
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
