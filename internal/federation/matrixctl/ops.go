package matrixctl

import (
	"context"
	"errors"
	"fmt"
	"strconv"
)

// Status runs the control script and merges the Synapse version when the
// admin API is configured. The control script remains authoritative for
// service state; an admin API failure is reported in SynapseVersionError
// instead of discarding the deployment status.
func (m *Manager) Status(ctx context.Context) (Status, error) {
	raw, err := m.run(ctx, "status")
	if err != nil {
		return Status{}, err
	}
	var status Status
	if err := decodeStrict(raw, &status); err != nil {
		return Status{}, fmt.Errorf("matrixctl: parse control script status: %w", err)
	}
	if m.adminConfigured() {
		version, err := m.ServerVersion(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return status, ctx.Err()
			}
			status.SynapseVersionError = err.Error()
		} else {
			status.SynapseVersion = version.ServerVersion
			status.SynapseVersionError = ""
		}
	}
	return status, nil
}

// Apply asks the control script to reconcile the deployment.
func (m *Manager) Apply(ctx context.Context) (ApplyResult, error) {
	m.mutate.Lock()
	defer m.mutate.Unlock()
	raw, err := m.run(ctx, "apply")
	if err != nil {
		return ApplyResult{}, err
	}
	var result ApplyResult
	if err := decodeStrict(raw, &result); err != nil {
		return ApplyResult{}, fmt.Errorf("matrixctl: parse control script apply result: %w", err)
	}
	return result, nil
}

// Enable asks the control script to enable the Matrix deployment.
func (m *Manager) Enable(ctx context.Context) error {
	return m.setEnabled(ctx, "enable")
}

// Disable asks the control script to disable the Matrix deployment.
func (m *Manager) Disable(ctx context.Context) error {
	return m.setEnabled(ctx, "disable")
}

// setEnabled runs an enable/disable command and validates its JSON result.
// The enabled field is required even though callers only receive an error.
func (m *Manager) setEnabled(ctx context.Context, command string) error {
	m.mutate.Lock()
	defer m.mutate.Unlock()
	raw, err := m.run(ctx, command)
	if err != nil {
		return err
	}
	var result struct {
		Enabled  *bool    `json:"enabled"`
		Services []string `json:"services"`
	}
	if err := decodeStrict(raw, &result); err != nil {
		return fmt.Errorf("matrixctl: parse control script %s result: %w", command, err)
	}
	if result.Enabled == nil {
		return fmt.Errorf("matrixctl: control script %s result has no enabled field", command)
	}
	return nil
}

// Restart restarts the named services. Service names are allowlisted and
// passed as separate arguments; no shell is involved.
func (m *Manager) Restart(ctx context.Context, services []string) error {
	if len(services) == 0 {
		return errors.New("matrixctl: at least one service is required")
	}
	args := make([]string, 0, len(services)+1)
	args = append(args, "restart")
	for _, service := range services {
		if err := validateService(service); err != nil {
			return err
		}
		args = append(args, service)
	}
	m.mutate.Lock()
	defer m.mutate.Unlock()
	_, err := m.run(ctx, args...)
	return err
}

// Logs returns the last tail lines of a service's logs. A tail of zero uses
// the control script default of 200 lines.
func (m *Manager) Logs(ctx context.Context, service string, tail int) (string, error) {
	if err := validateService(service); err != nil {
		return "", err
	}
	if tail < 0 || tail > 100000 {
		return "", fmt.Errorf("matrixctl: tail must be between 0 and 100000, got %d", tail)
	}
	tail = normalizeTail(tail)
	raw, err := m.run(ctx, "logs", service, "--tail", strconv.Itoa(tail))
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func normalizeTail(tail int) int {
	if tail == 0 {
		return 200
	}
	return tail
}

// AdminEnabled reports whether the Synapse Admin API is configured.
func (m *Manager) AdminEnabled() bool { return m.adminConfigured() }
