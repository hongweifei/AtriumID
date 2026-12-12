// Package bootstrap creates the first tenant, administrator and OIDC client so that a fresh
// installation is usable without a sequence of manual API calls.
package bootstrap

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/identity/auth"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/id"
)

// Params is the bootstrap input. Every field has a usable default at the command layer.
type Params struct {
	TenantSlug           string
	TenantName           string
	AdminUsername        string
	AdminEmail           string
	AdminPassword        string
	ClientID             string
	ClientName           string
	RedirectURIs         []string
	BackchannelLogoutURI string
	Scopes               []string
	GrantTypes           []string
}

// Result reports what exists after the run. Secrets are only filled when this run created them.
type Result struct {
	TenantID      uuid.UUID `json:"tenant_id"`
	TenantSlug    string    `json:"tenant_slug"`
	AdminUserID   uuid.UUID `json:"admin_user_id"`
	AdminUsername string    `json:"admin_username"`
	AdminPassword string    `json:"admin_password,omitempty"`
	ClientID      string    `json:"client_id,omitempty"`
	ClientSecret  string    `json:"client_secret,omitempty"`
	Issuer        string    `json:"issuer"`
	CreatedTenant bool      `json:"created_tenant"`
	CreatedAdmin  bool      `json:"created_admin"`
	CreatedClient bool      `json:"created_client"`
}

// Run creates the tenant, administrator and client idempotently.
func Run(ctx context.Context, st *store.Store, cfg *config.Config, params Params, log *slog.Logger) (*Result, error) {
	now := time.Now().UTC()
	params.TenantSlug = strings.TrimSpace(params.TenantSlug)
	params.AdminUsername = strings.TrimSpace(params.AdminUsername)
	params.AdminEmail = strings.TrimSpace(params.AdminEmail)
	if params.TenantSlug == "" {
		return nil, errors.New("bootstrap: 租户标识不能为空")
	}
	if params.TenantName == "" {
		params.TenantName = params.TenantSlug
	}
	if params.AdminUsername == "" {
		return nil, errors.New("bootstrap: 管理员账号不能为空")
	}
	if params.AdminEmail == "" {
		params.AdminEmail = params.AdminUsername + "@" + cfg.Issuer.Hostname()
	}
	if params.ClientName == "" {
		params.ClientName = params.ClientID
	}
	if len(params.Scopes) == 0 {
		params.Scopes = []string{"openid", "profile", "email", "offline_access"}
	}
	if len(params.GrantTypes) == 0 {
		params.GrantTypes = []string{"authorization_code", "refresh_token"}
	}

	result := &Result{Issuer: cfg.Issuer.String(), TenantSlug: params.TenantSlug}

	tenant, err := st.TenantBySlug(ctx, params.TenantSlug)
	switch {
	case err == nil:
	case errors.Is(err, store.ErrNotFound):
		tenant = &store.Tenant{
			ID: id.New(), Slug: params.TenantSlug, Name: params.TenantName,
			Status: "active", CreatedAt: now, UpdatedAt: now,
		}
		result.CreatedTenant = true
	default:
		return nil, err
	}
	result.TenantID = tenant.ID

	admin, err := st.UserByUsername(ctx, tenant.ID, params.AdminUsername)
	switch {
	case err == nil:
	case errors.Is(err, store.ErrNotFound):
		password := params.AdminPassword
		if password == "" {
			password, err = auth.GeneratePassword(auth.PasswordPolicy{
				MinLength: cfg.Password.MinLength, MaxLength: cfg.Password.MaxLength,
				ReuseDepth: cfg.Password.ReuseDepth, MaxAge: cfg.Password.MaxAge,
				MinClasses: cfg.Password.MinClasses,
			}, []string{params.AdminUsername, params.AdminEmail, params.TenantSlug})
			if err != nil {
				return nil, err
			}
		} else if err := validatePassword(cfg, password, params); err != nil {
			return nil, err
		}
		hash, err := auth.HashPassword(password)
		if err != nil {
			return nil, err
		}
		admin = &store.User{
			ID: id.New(), TenantID: tenant.ID, Username: params.AdminUsername,
			Email: params.AdminEmail, DisplayName: params.AdminUsername, Status: "active",
			PasswordHash: hash, PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
		}
		result.CreatedAdmin = true
		result.AdminPassword = password
	default:
		return nil, err
	}
	result.AdminUserID = admin.ID
	result.AdminUsername = admin.Username

	var role *store.Role
	if !result.CreatedAdmin {
		role, err = st.RoleByKey(ctx, tenant.ID, "tenant.admin")
		if err != nil {
			return nil, err
		}
	}
	var client *store.Client
	clientSecret := ""
	if params.ClientID != "" {
		client, err = st.ClientByClientID(ctx, params.ClientID)
		switch {
		case err == nil:
		case errors.Is(err, store.ErrNotFound):
			secret, err := randomToken()
			if err != nil {
				return nil, err
			}
			digest := sha256Sum(secret)
			client = &store.Client{
				ID: id.New(), TenantID: tenant.ID, ClientID: params.ClientID,
				Name: params.ClientName, IsPublic: false, SecretHash: digest,
				RedirectURIs: params.RedirectURIs, PostLogoutRedirectURIs: []string{},
				GrantTypes: params.GrantTypes, Scopes: params.Scopes,
				RequirePKCE: true, BackchannelLogoutURI: params.BackchannelLogoutURI,
				CreatedAt: now,
			}
			clientSecret = secret
			result.CreatedClient = true
		default:
			return nil, err
		}
		result.ClientID = client.ClientID
		result.ClientSecret = clientSecret
	}

	err = st.InTx(ctx, func(tx *store.Store) error {
		if result.CreatedTenant {
			if err := tx.CreateTenant(ctx, tenant); err != nil {
				return err
			}
			if _, err := tx.SetE2EEPolicy(ctx, tenant.ID, policy.ScopeTenant, nil, policy.LevelRequired, nil, now); err != nil {
				return err
			}
		}
		if result.CreatedAdmin {
			if err := tx.CreateUser(ctx, admin); err != nil {
				return err
			}
			if role == nil {
				var err error
				role, err = tx.RoleByKey(ctx, tenant.ID, "tenant.admin")
				if err != nil {
					return err
				}
			}
			if err := tx.CreateBinding(ctx, &store.Binding{
				ID: id.New(), TenantID: tenant.ID, RoleID: role.ID, RoleKey: role.Key,
				SubjectKind: "user", SubjectID: admin.ID, ScopeKind: policy.ScopeTenant, CreatedAt: now,
			}); err != nil {
				return err
			}
			if err := appendAudit(ctx, tx, &tenant.ID, "bootstrap", "identity.user.created", "user", admin.ID.String()); err != nil {
				return err
			}
			if err := appendEvent(ctx, tx, events.KindUserCreated, events.AggregateUser, admin.ID, &tenant.ID, events.UserCreated{
				UserID: admin.ID, TenantID: tenant.ID, Username: admin.Username,
				Email: admin.Email, DisplayName: admin.DisplayName,
			}, now); err != nil {
				return err
			}
		}
		if result.CreatedClient && client != nil {
			if err := tx.CreateClient(ctx, client); err != nil {
				return err
			}
			if err := appendAudit(ctx, tx, &tenant.ID, "bootstrap", "oidc.client.created", "client", client.ClientID); err != nil {
				return err
			}
		}
		if result.CreatedTenant {
			return appendAudit(ctx, tx, &tenant.ID, "bootstrap", "tenant.created", "tenant", tenant.ID.String())
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	log.InfoContext(ctx, "bootstrap finished",
		"tenant", tenant.Slug, "created_tenant", result.CreatedTenant,
		"created_admin", result.CreatedAdmin, "created_client", result.CreatedClient)
	if !result.CreatedAdmin && params.AdminPassword != "" {
		log.WarnContext(ctx, "管理员已存在，未修改其口令")
	}
	return result, nil
}

func validatePassword(cfg *config.Config, password string, params Params) error {
	p := auth.PasswordPolicy{
		MinLength: cfg.Password.MinLength, MaxLength: cfg.Password.MaxLength,
		ReuseDepth: cfg.Password.ReuseDepth, MaxAge: cfg.Password.MaxAge,
		MinClasses: cfg.Password.MinClasses,
	}
	return p.Validate(context.Background(), auth.PasswordChange{
		New:        password,
		Attributes: []string{params.AdminUsername, params.AdminEmail, params.TenantSlug},
		Now:        time.Now().UTC(),
	})
}

func randomToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("bootstrap: 生成客户端密钥失败: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func sha256Sum(value string) []byte {
	sum := sha256.Sum256([]byte(value))
	return sum[:]
}

func appendAudit(ctx context.Context, tx *store.Store, tenantID *uuid.UUID, actor, action, targetType, targetID string) error {
	return tx.AppendAudit(ctx, &store.AuditEntry{
		ID: id.New(), OccurredAt: time.Now().UTC(), TenantID: tenantID,
		ActorType: "service", ActorID: actor, Action: action,
		TargetType: targetType, TargetID: targetID, Outcome: "success",
	})
}

func appendEvent(ctx context.Context, tx *store.Store, kind, aggregateType string, aggregateID uuid.UUID, tenantID *uuid.UUID, payload any, at time.Time) error {
	body, err := events.Encode(payload)
	if err != nil {
		return err
	}
	return tx.AppendEvent(ctx, &store.DomainEvent{
		ID: id.New(), Kind: kind, TenantID: tenantID, AggregateType: aggregateType,
		AggregateID: aggregateID, Payload: body, OccurredAt: at,
	})
}
