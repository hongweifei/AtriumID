package httpapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/atrium-platform/atrium/internal/federation/matrixctl"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/envfile"
)

const (
	// matrixRequestTimeout bounds read-only Synapse/control-script calls made
	// while rendering a console page or an admin listing.
	matrixRequestTimeout = 20 * time.Second
	// matrixApplyTimeout bounds apply, enable and disable from an HTTP request.
	// setup.sh may rebuild and start containers, so it matches the sidecar's
	// 15-minute lifecycle allowance.
	matrixApplyTimeout = 15 * time.Minute
	// matrixRestartTimeout bounds a plain service restart, which does not run
	// setup.sh.
	matrixRestartTimeout = 4 * time.Minute
	// matrixDefaultLimit and matrixMaxLimit bound list pagination.
	matrixDefaultLimit = 50
	matrixMaxLimit     = 500
)

// matrixServices lists the compose services the console offers for restart and
// logs. matrixctl validates the names again before invoking the control script.
var matrixServices = []string{"matrix-postgres", "mas", "synapse", "client", "matrix-proxy"}

// matrixServiceAllowed reports whether service is managed by the control script.
func matrixServiceAllowed(service string) bool {
	for _, allowed := range matrixServices {
		if service == allowed {
			return true
		}
	}
	return false
}

var errMatrixUnavailable = errors.New("server: Matrix 控制面未启用")

// matrixManager is the part of matrixctl.Manager the HTTP surface uses. It is
// an interface so handlers can be exercised without Docker or Synapse.
type matrixManager interface {
	ServerName() string
	AdminEnabled() bool
	Status(ctx context.Context) (matrixctl.Status, error)
	Apply(ctx context.Context) (matrixctl.ApplyResult, error)
	Enable(ctx context.Context) error
	Disable(ctx context.Context) error
	Restart(ctx context.Context, services []string) error
	Logs(ctx context.Context, service string, tail int) (string, error)
	Users(ctx context.Context, search string, from, limit int) (matrixctl.UserPage, error)
	DeactivateUser(ctx context.Context, userID string, erase bool) error
	Rooms(ctx context.Context, search string, from, limit int) (matrixctl.RoomPage, error)
	DeleteRoom(ctx context.Context, roomID string, block, purge bool) error
	Media(ctx context.Context, serverName string, from, limit int) (matrixctl.MediaPage, error)
	PurgeMediaCache(ctx context.Context, before time.Time) (int64, error)
	ServerVersion(ctx context.Context) (matrixctl.ServerVersion, error)
}

// execRunner executes the deployment control script directly. No shell is
// involved: the script path is the program and arguments are passed verbatim.
type execRunner struct{}

func (execRunner) Run(ctx context.Context, name string, args []string, env []string) ([]byte, []byte, error) {
	command := exec.CommandContext(ctx, name, args...)
	command.Env = env
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

// newMatrixManager builds the control-plane manager from the runtime config.
// A remote ControlURL takes precedence over the local script; in that mode the
// script paths are passed through but are not required by matrixctl.
func newMatrixManager(cfg *config.Config) (*matrixctl.Manager, error) {
	envFile := cfg.EnvFile
	if envFile != "" {
		absolute, err := filepath.Abs(envFile)
		if err != nil {
			return nil, fmt.Errorf("resolve environment file: %w", err)
		}
		envFile = absolute
	}
	managerConfig := matrixctl.Config{
		DeployDir:     cfg.Matrix.DeployDir,
		ControlScript: cfg.Matrix.ControlScript,
		EnvFile:       envFile,
		AdminURL:      cfg.Matrix.AdminURL,
		AdminToken:    cfg.Matrix.AdminToken,
		ServerName:    cfg.Matrix.ServerName,
	}
	if cfg.Matrix.ControlURL != "" {
		managerConfig.ControlURL = cfg.Matrix.ControlURL
		managerConfig.ControlToken = cfg.Matrix.ControlToken
	} else {
		managerConfig.Runner = execRunner{}
	}
	return matrixctl.New(managerConfig)
}

// extendMatrixWriteDeadline lets a synchronous apply outlive the server's
// default 30-second write timeout so the operator receives the real result.
func extendMatrixWriteDeadline(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(matrixApplyTimeout + 30*time.Second))
}

// mergeEnvAtomic writes updates through envfile.Merge into a sibling temporary
// file and renames it over the environment file, keeping a .bak copy of the
// previous contents.
func mergeEnvAtomic(path string, updates map[string]string) error {
	commit, abort, err := stageEnvMerge(path, updates)
	if err != nil {
		return err
	}
	_ = abort
	return commit()
}

// stageEnvMerge prepares the merged environment file without touching path. commit
// replaces the file and keeps a .bak copy; abort discards the staging file. Callers
// that must not partially write use commit only after their other writes succeeded.
func stageEnvMerge(path string, updates map[string]string) (commit func() error, abort func(), err error) {
	info, statErr := os.Stat(path)
	exists := statErr == nil
	if statErr != nil && !os.IsNotExist(statErr) {
		return nil, nil, statErr
	}
	mode := os.FileMode(0o600)
	if exists {
		mode = info.Mode().Perm()
	}
	var original []byte
	if exists {
		original, err = os.ReadFile(path)
		if err != nil {
			return nil, nil, err
		}
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".atrium-env-*")
	if err != nil {
		return nil, nil, err
	}
	tempPath := temp.Name()
	if exists {
		if _, err := temp.Write(original); err != nil {
			temp.Close()
			os.Remove(tempPath)
			return nil, nil, err
		}
	}
	if err := temp.Close(); err != nil {
		os.Remove(tempPath)
		return nil, nil, err
	}
	if err := os.Chmod(tempPath, mode); err != nil {
		os.Remove(tempPath)
		return nil, nil, err
	}
	if err := envfile.Merge(tempPath, updates); err != nil {
		os.Remove(tempPath)
		return nil, nil, err
	}
	abort = func() { os.Remove(tempPath) }
	commit = func() error {
		defer os.Remove(tempPath)
		if exists {
			_ = os.WriteFile(path+".bak", original, 0o600)
		}
		if err := os.Rename(tempPath, path); err != nil {
			merged, readErr := os.ReadFile(tempPath)
			if readErr != nil {
				return errors.Join(err, readErr)
			}
			// The environment file may be a bind-mounted file inside a container;
			// renaming over it fails with EBUSY even though the file is writable.
			if writeErr := writeMergedEnvInPlace(path, merged, mode); writeErr != nil {
				return errors.Join(err, writeErr)
			}
			return nil
		}
		return os.Chmod(path, 0o600)
	}
	return commit, abort, nil
}

// writeMergedEnvInPlace rewrites an environment file that cannot be replaced by
// rename. It preserves the caller-provided mode and restores 0600 afterwards.
func writeMergedEnvInPlace(path string, data []byte, mode os.FileMode) error {
	if err := os.WriteFile(path, data, mode); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

// matrixStatus reads the deployment status under a bounded context.
func (s *Server) matrixStatus(ctx context.Context) (matrixctl.Status, error) {
	if s.matrix == nil {
		return matrixctl.Status{}, errMatrixUnavailable
	}
	callCtx, cancel := context.WithTimeout(ctx, matrixRequestTimeout)
	defer cancel()
	return s.matrix.Status(callCtx)
}

// applyMatrix reconciles the deployment and waits for the control script.
func (s *Server) applyMatrix(ctx context.Context) (matrixctl.ApplyResult, error) {
	if s.matrix == nil {
		return matrixctl.ApplyResult{}, errMatrixUnavailable
	}
	callCtx, cancel := context.WithTimeout(ctx, matrixApplyTimeout)
	defer cancel()
	return s.matrix.Apply(callCtx)
}

// restartMatrix restarts selected services under a bounded context.
func (s *Server) restartMatrix(ctx context.Context, services []string) error {
	if s.matrix == nil {
		return errMatrixUnavailable
	}
	callCtx, cancel := context.WithTimeout(ctx, matrixRestartTimeout)
	defer cancel()
	return s.matrix.Restart(callCtx, services)
}

// enableMatrix starts the Matrix deployment under a bounded context.
func (s *Server) enableMatrix(ctx context.Context) error {
	if s.matrix == nil {
		return errMatrixUnavailable
	}
	callCtx, cancel := context.WithTimeout(ctx, matrixApplyTimeout)
	defer cancel()
	return s.matrix.Enable(callCtx)
}

// disableMatrix stops the Matrix deployment under a bounded context.
func (s *Server) disableMatrix(ctx context.Context) error {
	if s.matrix == nil {
		return errMatrixUnavailable
	}
	callCtx, cancel := context.WithTimeout(ctx, matrixApplyTimeout)
	defer cancel()
	return s.matrix.Disable(callCtx)
}

// matrixCall runs a read-only admin listing under a bounded context.
func matrixCall[T any](ctx context.Context, call func(context.Context) (T, error)) (T, error) {
	callCtx, cancel := context.WithTimeout(ctx, matrixRequestTimeout)
	defer cancel()
	return call(callCtx)
}
