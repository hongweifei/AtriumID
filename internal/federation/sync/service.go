// Package sync consumes the account server change stream and applies it to Matrix.
package sync

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/federation/matrix"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/id"
)

// Service applies domain events to the homeserver.
type Service struct {
	cfg     *config.SyncServiceConfig
	log     *slog.Logger
	st      *store.Store
	mx      *matrix.Client
	metrics *metrics
	now     func() time.Time
}

// New builds the synchronisation service.
func New(cfg *config.SyncServiceConfig, log *slog.Logger, st *store.Store, mx *matrix.Client) *Service {
	return &Service{cfg: cfg, log: log, st: st, mx: mx, metrics: newMetrics(), now: time.Now}
}

// Run drains the stream until the context ends.
func (s *Service) Run(ctx context.Context) {
	backoff := s.cfg.Sync.PollInterval
	for {
		processed, err := s.Drain(ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return
			}
			if errors.Is(err, store.ErrConsumerLocked) {
				s.log.DebugContext(ctx, "sync consumer lock is held; retrying later")
				if !sleep(ctx, s.cfg.Sync.PollInterval) {
					return
				}
				continue
			}
			s.metrics.failures.Inc()
			s.log.ErrorContext(ctx, "synchronisation step failed", "error", err)
			if !sleep(ctx, backoff) {
				return
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = s.cfg.Sync.PollInterval
		if processed == 0 && !sleep(ctx, s.cfg.Sync.PollInterval) {
			return
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// Drain acquires the consumer lock, then processes one batch. Admin replay/clear uses the
// same lock so it cannot race a batch that is reading and advancing the cursor.
func (s *Service) Drain(ctx context.Context) (int, error) {
	lock, err := s.st.AcquireConsumerLock(ctx, s.cfg.Sync.ConsumerName, false)
	if err != nil {
		return 0, err
	}
	defer lock.Release()
	locked := *s
	locked.st = lock.Store()
	return locked.drain(ctx)
}

// drain processes one batch and reports how many events were applied.
func (s *Service) drain(ctx context.Context) (int, error) {
	cursor, err := s.st.ConsumerCursor(ctx, s.cfg.Sync.ConsumerName)
	if err != nil {
		return 0, err
	}
	batch, err := s.st.EventsAfter(ctx, cursor, s.cfg.Sync.Batch)
	if err != nil {
		return 0, err
	}
	head, err := s.st.LatestEventSequence(ctx)
	if err != nil {
		return 0, err
	}
	s.metrics.backlog.Set(float64(head - cursor))
	applied := 0
	for _, event := range batch {
		handler := handlerName(event.Kind)
		applyCtx, cancel := context.WithTimeout(ctx, s.cfg.Sync.EventTimeout)
		err := s.apply(applyCtx, event)
		cancel()
		if err != nil {
			s.metrics.events.WithLabelValues(event.Kind, "failure").Inc()
			if recordErr := s.recordDeadLetter(ctx, event, handler, err); recordErr != nil {
				return applied, fmt.Errorf("apply event %d (%s): %w", event.Seq, event.Kind, errors.Join(err, recordErr))
			}
			s.metrics.deadLetters.WithLabelValues(event.Kind, handler).Inc()
			return applied, fmt.Errorf("apply event %d (%s): %w", event.Seq, event.Kind, err)
		}
		if err := s.st.AdvanceConsumer(ctx, s.cfg.Sync.ConsumerName, event.Seq, s.now().UTC()); err != nil {
			return applied, err
		}
		s.metrics.events.WithLabelValues(event.Kind, "success").Inc()
		s.metrics.lastSuccess.SetToCurrentTime()
		applied++
	}
	if len(batch) > 0 {
		s.metrics.backlog.Set(float64(head - batch[len(batch)-1].Seq))
	}
	return applied, nil
}

const maxDeadLetterError = 2048

// newDeadLetter builds the durable failure record for one event handler attempt.
func newDeadLetter(event store.DomainEvent, handler string, applyErr error, at time.Time) *store.MatrixDeadLetter {
	message := applyErr.Error()
	if len(message) > maxDeadLetterError {
		message = message[:maxDeadLetterError] + "…"
	}
	return &store.MatrixDeadLetter{
		EventSeq:      event.Seq,
		EventID:       event.ID,
		TenantID:      event.TenantID,
		Kind:          event.Kind,
		Handler:       handler,
		LastError:     message,
		Attempts:      1,
		FirstFailedAt: at,
		LastFailedAt:  at,
	}
}

// recordDeadLetter persists the failure independently of the expired apply context so a
// timeout still leaves an operator-visible record.
func (s *Service) recordDeadLetter(ctx context.Context, event store.DomainEvent, handler string, applyErr error) error {
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	at := s.now().UTC()
	if err := s.st.RecordMatrixDeadLetter(recordCtx, newDeadLetter(event, handler, applyErr, at)); err != nil {
		s.log.ErrorContext(ctx, "record matrix dead letter", "event_seq", event.Seq, "handler", handler, "error", err)
		return err
	}
	return nil
}

func handlerName(kind string) string {
	switch kind {
	case events.KindUserCreated, events.KindUserProfileUpdated:
		return "user.provision"
	case events.KindUserDisabled, events.KindUserArchived:
		return "user.deactivate"
	case events.KindSpaceCreated:
		return "space.provision"
	case events.KindUserMoved, events.KindRoleBindingCreated, events.KindRoleBindingRemoved,
		events.KindGroupMemberChanged, events.KindSpaceUpdated:
		return "space.power_levels"
	default:
		return "noop"
	}
}

func (s *Service) apply(ctx context.Context, event store.DomainEvent) error {
	handler := handlerName(event.Kind)
	applied, err := s.st.MatrixEventApplied(ctx, event.ID, handler)
	if err != nil {
		return err
	}
	if applied {
		s.log.DebugContext(ctx, "event already applied", "event_id", event.ID, "handler", handler)
		return nil
	}
	switch event.Kind {
	case events.KindUserCreated, events.KindUserProfileUpdated:
		err = s.provisionUser(ctx, event)
	case events.KindUserDisabled, events.KindUserArchived:
		err = s.deactivateUser(ctx, event)
	case events.KindSpaceCreated:
		err = s.provisionSpace(ctx, event)
	case events.KindUserMoved, events.KindRoleBindingCreated, events.KindRoleBindingRemoved,
		events.KindGroupMemberChanged, events.KindSpaceUpdated:
		err = s.refreshTenantSpaces(ctx, event)
	case events.KindE2EEPolicyChanged, events.KindMFAPolicyChanged, events.KindSessionRevoked:
		return nil
	default:
		s.log.DebugContext(ctx, "unhandled event kind", "kind", event.Kind)
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := s.st.MarkMatrixApplied(ctx, event.ID, handler, s.now().UTC()); err != nil {
		return err
	}
	return nil
}

func (s *Service) provisionUser(ctx context.Context, event store.DomainEvent) error {
	user, err := s.st.UserByID(ctx, event.AggregateID)
	if err != nil {
		if err == store.ErrNotFound {
			return nil
		}
		return err
	}
	payload, err := events.Decode[events.UserCreated](event.Payload)
	if err != nil && event.Kind == events.KindUserCreated {
		return err
	}
	displayName := user.DisplayName
	if displayName == "" {
		displayName = payload.DisplayName
	}
	localpart := matrix.LocalpartFor(s.cfg.Matrix.UserLocalpart, user.ID)
	matrixID, err := s.mx.Register(ctx, localpart, displayName)
	if err != nil {
		return err
	}
	if err := s.mx.SetDisplayName(ctx, localpart, displayName); err != nil {
		return err
	}
	if err := s.st.UpsertMatrixUser(ctx, &store.MatrixUser{
		UserID: user.ID, Localpart: localpart, MatrixID: matrixID,
		State: "provisioned", DisplayName: displayName, SyncedAt: s.now().UTC(),
	}); err != nil {
		return err
	}
	return s.audit(ctx, &user.TenantID, "matrix.user.provisioned", "user", user.ID.String(), map[string]any{
		"matrix_id": matrixID, "localpart": localpart,
	})
}

func (s *Service) deactivateUser(ctx context.Context, event store.DomainEvent) error {
	mapping, err := s.st.MatrixUserByUserID(ctx, event.AggregateID)
	if err != nil {
		if err == store.ErrNotFound {
			return nil
		}
		return err
	}
	if mapping.State == "deactivated" {
		return nil
	}
	if err := s.mx.Deactivate(ctx, mapping.MatrixID); err != nil {
		return err
	}
	mapping.State = "deactivated"
	mapping.SyncedAt = s.now().UTC()
	if err := s.st.UpsertMatrixUser(ctx, mapping); err != nil {
		return err
	}
	return s.audit(ctx, event.TenantID, "matrix.user.deactivated", "user", mapping.UserID.String(), map[string]any{
		"matrix_id": mapping.MatrixID,
	})
}

func (s *Service) provisionSpace(ctx context.Context, event store.DomainEvent) error {
	space, err := s.st.SpaceByID(ctx, event.AggregateID)
	if err != nil {
		if err == store.ErrNotFound {
			return nil
		}
		return err
	}
	payload, err := events.Decode[events.SpaceCreated](event.Payload)
	if err != nil {
		return err
	}
	level, err := s.st.SpacePolicyContext(ctx, space.ID)
	if err != nil {
		return err
	}
	encryption, err := policy.EncryptionContent(level, payload.EncryptRoom)
	if err != nil {
		if auditErr := s.audit(ctx, &space.TenantID, "matrix.space.rejected", "space", space.ID.String(), map[string]any{
			"reason": "e2ee_policy_forbidden", "policy": level,
		}); auditErr != nil {
			return auditErr
		}
		return errors.New("sync: encryption forbidden by current policy")
	}
	encryptRoom := encryption != nil
	roomID := space.MatrixRoomID
	if roomID == "" {
		aliasKey := matrix.SpaceAliasKey(space.ID)
		created, err := s.mx.CreateRoom(ctx, aliasKey, space.Name, encryptRoom)
		if err != nil {
			if !matrix.Is(err, "M_ROOM_IN_USE") {
				return err
			}
			alias := matrix.RoomAlias(s.cfg.Matrix.ServerName, s.cfg.Matrix.AliasPrefix, aliasKey)
			resolved, resolveErr := s.mx.ResolveAlias(ctx, alias)
			if resolveErr != nil {
				return resolveErr
			}
			created = resolved
		}
		roomID = created
		if err := s.st.SetSpaceRoom(ctx, space.ID, roomID, "ready", s.now().UTC()); err != nil {
			return err
		}
		space.MatrixRoomID = roomID
		space.Status = "ready"
	}
	if err := s.refreshSpace(ctx, space); err != nil {
		return err
	}
	return s.audit(ctx, &space.TenantID, "matrix.space.provisioned", "space", space.ID.String(), map[string]any{
		"room_id": roomID, "encrypted": encryptRoom,
	})
}

func (s *Service) refreshTenantSpaces(ctx context.Context, event store.DomainEvent) error {
	if event.TenantID == nil {
		return nil
	}
	spaces, err := s.st.ListSpaces(ctx, *event.TenantID)
	if err != nil {
		return err
	}
	for _, space := range spaces {
		if space.MatrixRoomID == "" {
			continue
		}
		if err := s.refreshSpace(ctx, &space); err != nil {
			return err
		}
	}
	return nil
}

// refreshSpace rewrites the power level state event and converges membership.
func (s *Service) refreshSpace(ctx context.Context, space *store.Space) error {
	if space.MatrixRoomID == "" {
		return nil
	}
	subjects, err := s.st.SpacePowerSubjects(ctx, space.TenantID, space.ID)
	if err != nil {
		return err
	}
	levels := matrix.NewPowerLevels()
	levels.Grant(matrix.MatrixUserID(s.cfg.Matrix.ServerName, s.cfg.Matrix.SenderLocalpart), 100)
	var participants []string
	for _, subject := range subjects {
		mapping, err := s.st.MatrixUserByUserID(ctx, subject.UserID)
		if err != nil {
			if err == store.ErrNotFound {
				s.log.WarnContext(ctx, "space subject has no Matrix identity", "user_id", subject.UserID, "space_id", space.ID)
				continue
			}
			return err
		}
		if mapping.State != "provisioned" {
			continue
		}
		levels.Grant(mapping.MatrixID, subject.Level)
		if subject.Level > 0 {
			participants = append(participants, mapping.Localpart)
		}
	}
	if err := s.mx.PutState(ctx, space.MatrixRoomID, "m.room.power_levels", "", levels.Content()); err != nil {
		return err
	}
	invited := 0
	for _, localpart := range participants {
		userID := matrix.MatrixUserID(s.cfg.Matrix.ServerName, localpart)
		if err := s.mx.Invite(ctx, space.MatrixRoomID, userID); err != nil {
			return err
		}
		if err := s.mx.Join(ctx, space.MatrixRoomID, localpart); err != nil {
			return err
		}
		invited++
	}
	if space.Encrypted && s.cfg.Matrix.ArchiverMXID != "" {
		if err := s.mx.Invite(ctx, space.MatrixRoomID, s.cfg.Matrix.ArchiverMXID); err != nil {
			return err
		}
	}
	return s.audit(ctx, &space.TenantID, "matrix.space.power_levels", "space", space.ID.String(), map[string]any{
		"room_id": space.MatrixRoomID, "users": levels.Subjects(),
		"participants": invited, "archiver_invited": space.Encrypted && s.cfg.Matrix.ArchiverMXID != "",
	})
}

func (s *Service) audit(ctx context.Context, tenantID *uuid.UUID, action, targetType, targetID string, detail any) error {
	body, err := json.Marshal(detail)
	if err != nil {
		return fmt.Errorf("sync: marshal audit detail: %w", err)
	}
	return s.st.InTx(ctx, func(tx *store.Store) error {
		return tx.AppendAudit(ctx, &store.AuditEntry{
			ID: id.New(), OccurredAt: s.now().UTC(), TenantID: tenantID,
			ActorType: "service", ActorID: "matrix-sync",
			Action: action, TargetType: targetType, TargetID: targetID,
			Outcome: "success", RequestID: "", Detail: body,
		})
	})
}

// ASHandler serves the application service callback surface and the metrics endpoint.
func (s *Service) ASHandler() http.Handler {
	router := chi.NewRouter()
	router.Use(platform.RequestID, platform.Recover(s.log))
	router.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := s.st.Ping(r.Context()); err != nil {
			platform.WriteProblem(w, r, http.StatusServiceUnavailable, "store_unavailable", "中心存储不可达")
			return
		}
		platform.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	router.Handle("/metrics", s.metrics.handler())
	router.Route("/_matrix/app/v1", func(r chi.Router) {
		r.Use(s.requireHomeserver)
		r.Put("/transactions/{txnID}", func(w http.ResponseWriter, r *http.Request) {
			platform.WriteJSON(w, http.StatusOK, map[string]any{})
		})
		r.Get("/users/{userID}", s.asQueryUser)
		r.Get("/rooms/{alias}", s.asQueryRoom)
	})
	return router
}

func (s *Service) requireHomeserver(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := r.URL.Query().Get("access_token")
		if token == "" {
			header := r.Header.Get("Authorization")
			if strings.HasPrefix(header, "Bearer ") {
				token = strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
			}
		}
		if subtle.ConstantTimeCompare([]byte(token), []byte(s.cfg.Matrix.HSToken)) != 1 {
			platform.WriteProblem(w, r, http.StatusUnauthorized, "unauthorized", "缺少有效的 homeserver 令牌")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func urlPathUnescape(value string) (string, error) { return url.PathUnescape(value) }

func (s *Service) asQueryUser(w http.ResponseWriter, r *http.Request) {
	matrixID := chi.URLParam(r, "userID")
	if unescaped, err := urlPathUnescape(matrixID); err == nil {
		matrixID = unescaped
	}
	if _, err := s.st.MatrixUserByMatrixID(r.Context(), matrixID); err != nil {
		if err == store.ErrNotFound {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "该用户不由本应用服务管理")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{})
}

func (s *Service) asQueryRoom(w http.ResponseWriter, r *http.Request) {
	alias := chi.URLParam(r, "alias")
	if unescaped, err := urlPathUnescape(alias); err == nil {
		alias = unescaped
	}
	id, ok := matrix.SpaceIDFromAlias(alias)
	if !ok {
		platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "该别名不由本应用服务管理")
		return
	}
	if _, err := s.st.SpaceByID(r.Context(), id); err != nil {
		if err == store.ErrNotFound {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "空间不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{})
}
