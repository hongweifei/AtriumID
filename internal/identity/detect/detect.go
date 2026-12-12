// Package detect implements security event detection and alert delivery.
//
// Detection state lives in PostgreSQL: a single-machine deployment needs no additional
// service, and the state survives process restarts together with the rest of the account data.
package detect

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// State is the persistence required by the detector, implemented by the PostgreSQL store.
type State interface {
	IncrementCounter(ctx context.Context, key string, window time.Duration, now time.Time) (int64, error)
	ResetCounter(ctx context.Context, key string) error
	AddDevice(ctx context.Context, userID uuid.UUID, deviceID string, now time.Time) (bool, error)
	CountDevices(ctx context.Context, userID uuid.UUID) (int64, error)
	LastCountry(ctx context.Context, userID uuid.UUID) (string, bool, error)
	SetCountry(ctx context.Context, userID uuid.UUID, country string, now time.Time) error
}

// Mailer delivers alert email through the shared mail client.
type Mailer interface {
	SendAlert(ctx context.Context, subject, body string) error
}

// Config wires detection to its state and alert channels.
type Config struct {
	State        State
	AlertURL     string
	AlertSecret  string
	AlertTimeout time.Duration
	Mailer       Mailer
	Logger       *slog.Logger
	Thresholds   Thresholds
}

// Observation describes one authentication attempt.
type Observation struct {
	TenantID  uuid.UUID
	UserID    uuid.UUID
	Username  string
	IP        string
	Country   string
	DeviceID  string
	UserAgent string
}

// Signal is a detected security condition.
type Signal struct {
	Kind       string    `json:"kind"`
	Severity   string    `json:"severity"`
	TenantID   uuid.UUID `json:"tenant_id"`
	UserID     uuid.UUID `json:"user_id"`
	Username   string    `json:"username"`
	IP         string    `json:"ip"`
	Country    string    `json:"country"`
	Count      int64     `json:"count"`
	DetectedAt time.Time `json:"detected_at"`
	Detail     string    `json:"detail"`
}

// Thresholds bound the detection windows.
type Thresholds struct {
	UserFailures int64
	UserWindow   time.Duration
	IPFailures   int64
	IPWindow     time.Duration
	MFAFailures  int64
	MFAWindow    time.Duration
}

// DefaultThresholds are the platform defaults.
func DefaultThresholds() Thresholds {
	return Thresholds{
		UserFailures: 5,
		UserWindow:   5 * time.Minute,
		IPFailures:   20,
		IPWindow:     5 * time.Minute,
		MFAFailures:  5,
		MFAWindow:    10 * time.Minute,
	}
}

// DeviceObservation is what a successful login taught the detector.
type DeviceObservation struct {
	NewDevice       bool
	UnusualLocation bool
}

// Service records attempts and delivers alerts.
type Service struct {
	state      State
	alerts     string
	secret     []byte
	httpClient *http.Client
	mailer     Mailer
	log        *slog.Logger
	thresholds Thresholds
	now        func() time.Time
}

// New builds the detector.
func New(cfg Config) (*Service, error) {
	if cfg.State == nil {
		return nil, errors.New("detect: state store is required")
	}
	timeout := cfg.AlertTimeout
	if timeout == 0 {
		timeout = 5 * time.Second
	}
	thresholds := cfg.Thresholds
	if thresholds == (Thresholds{}) {
		thresholds = DefaultThresholds()
	}
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	return &Service{
		state:      cfg.State,
		alerts:     cfg.AlertURL,
		secret:     []byte(cfg.AlertSecret),
		httpClient: &http.Client{Timeout: timeout},
		mailer:     cfg.Mailer,
		log:        log,
		thresholds: thresholds,
		now:        time.Now,
	}, nil
}

// RecordFailure counts a rejected credential and emits a signal when a threshold is crossed.
func (s *Service) RecordFailure(ctx context.Context, obs Observation, factor string) error {
	now := s.now().UTC()
	userKey := fmt.Sprintf("fail:user:%s:%s", obs.TenantID, obs.Username)
	ipKey := fmt.Sprintf("fail:ip:%s", obs.IP)
	userCount, err := s.state.IncrementCounter(ctx, userKey, s.thresholds.UserWindow, now)
	if err != nil {
		return err
	}
	ipCount, err := s.state.IncrementCounter(ctx, ipKey, s.thresholds.IPWindow, now)
	if err != nil {
		return err
	}
	if factor == "otp" {
		count, err := s.state.IncrementCounter(ctx, fmt.Sprintf("fail:mfa:%s", obs.UserID), s.thresholds.MFAWindow, now)
		if err != nil {
			return err
		}
		if count == s.thresholds.MFAFailures {
			return s.Alert(ctx, Signal{
				Kind: "mfa_failure_burst", Severity: "warning", TenantID: obs.TenantID, UserID: obs.UserID,
				Username: obs.Username, IP: obs.IP, Country: obs.Country, Count: count,
				DetectedAt: now, Detail: "连续多因素认证失败达到阈值",
			})
		}
	}
	if userCount == s.thresholds.UserFailures {
		if err := s.Alert(ctx, Signal{
			Kind: "brute_force", Severity: "critical", TenantID: obs.TenantID, UserID: obs.UserID,
			Username: obs.Username, IP: obs.IP, Country: obs.Country, Count: userCount,
			DetectedAt: now, Detail: "单一账号连续认证失败达到阈值",
		}); err != nil {
			return err
		}
	}
	if ipCount == s.thresholds.IPFailures {
		return s.Alert(ctx, Signal{
			Kind: "credential_stuffing", Severity: "critical", TenantID: obs.TenantID, UserID: obs.UserID,
			Username: obs.Username, IP: obs.IP, Country: obs.Country, Count: ipCount,
			DetectedAt: now, Detail: "单一来源地址失败次数达到阈值",
		})
	}
	return nil
}

// RecordSuccess updates the device and location baseline and reports anomalies.
func (s *Service) RecordSuccess(ctx context.Context, obs Observation) (DeviceObservation, error) {
	now := s.now().UTC()
	out := DeviceObservation{}
	if obs.DeviceID != "" {
		added, err := s.state.AddDevice(ctx, obs.UserID, obs.DeviceID, now)
		if err != nil {
			return out, err
		}
		if added {
			count, err := s.state.CountDevices(ctx, obs.UserID)
			if err != nil {
				return out, err
			}
			out.NewDevice = count > 1
		}
	}
	if obs.Country != "" {
		previous, known, err := s.state.LastCountry(ctx, obs.UserID)
		if err != nil {
			return out, err
		}
		out.UnusualLocation = known && previous != obs.Country
		if err := s.state.SetCountry(ctx, obs.UserID, obs.Country, now); err != nil {
			return out, err
		}
		if out.UnusualLocation {
			if err := s.Alert(ctx, Signal{
				Kind: "unusual_location", Severity: "warning", TenantID: obs.TenantID, UserID: obs.UserID,
				Username: obs.Username, IP: obs.IP, Country: obs.Country, Count: 1,
				DetectedAt: now, Detail: "登录国家与历史基线不同",
			}); err != nil {
				return out, err
			}
		}
	}
	if err := s.state.ResetCounter(ctx, fmt.Sprintf("fail:user:%s:%s", obs.TenantID, obs.Username)); err != nil {
		return out, err
	}
	return out, nil
}

func alertBody(signal Signal) string {
	return fmt.Sprintf("时间：%s\n类型：%s\n级别：%s\n租户：%s\n账号：%s\n来源地址：%s\n国家：%s\n计数：%d\n说明：%s\n",
		signal.DetectedAt.Format(time.RFC3339), signal.Kind, signal.Severity, signal.TenantID,
		signal.Username, signal.IP, signal.Country, signal.Count, signal.Detail)
}

// Alert delivers a signal to the configured webhook and never fails silently.
func (s *Service) Alert(ctx context.Context, signal Signal) error {
	s.log.WarnContext(ctx, "security signal",
		"kind", signal.Kind, "severity", signal.Severity, "tenant", signal.TenantID,
		"user", signal.Username, "ip", signal.IP, "count", signal.Count)
	if s.mailer != nil {
		if err := s.mailer.SendAlert(ctx, "[Atrium] 安全告警："+signal.Kind, alertBody(signal)); err != nil {
			s.log.ErrorContext(ctx, "email alert delivery", "kind", signal.Kind, "error", err)
		}
	}
	if s.alerts == "" {
		return nil
	}
	body, err := json.Marshal(signal)
	if err != nil {
		return fmt.Errorf("detect: marshal alert: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.alerts, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("detect: alert request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if len(s.secret) > 0 {
		mac := hmac.New(sha256.New, s.secret)
		mac.Write(body)
		req.Header.Set("X-Atrium-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("detect: alert delivery: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("detect: alert endpoint answered %d", resp.StatusCode)
	}
	return nil
}
