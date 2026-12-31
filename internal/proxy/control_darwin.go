package proxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/curedbylethe/nashkan/internal/domainrules"
)

var ErrProxyNotRunning = errors.New("no running proxy found")

// ControlSocketPath derives a private Unix socket path for a rules file.
// The short, per-user path works across shells and sudo even when TMPDIR differs.
func ControlSocketPath(rulesPath string) (string, error) {
	resolved, err := domainrules.ResolvePath(rulesPath)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(resolved))
	name := hex.EncodeToString(sum[:8]) + ".sock"
	uidDir := fmt.Sprintf("nashkan-%d", os.Getuid())
	return filepath.Join("/tmp", uidDir, name), nil
}

func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("create control directory: %w", err)
	}
	info, err := inspectControlDir(dir)
	if err != nil {
		return err
	}
	if info.Mode().Perm() != 0700 {
		if err := os.Chmod(dir, 0700); err != nil {
			return fmt.Errorf("secure control directory: %w", err)
		}
	}
	return nil
}

func inspectControlDir(dir string) (os.FileInfo, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, fmt.Errorf("inspect control directory: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("control directory %q must be a real directory", dir)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Getuid() {
		return nil, fmt.Errorf("control directory %q is not owned by the current user", dir)
	}
	return info, nil
}

func listenControl(sockPath string) (net.Listener, error) {
	if err := ensurePrivateDir(filepath.Dir(sockPath)); err != nil {
		return nil, err
	}
	// Keep the lock file so concurrent starts always lock the same inode.
	lock, err := os.OpenFile(sockPath+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("open control socket lock: %w", err)
	}
	defer lock.Close()
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		return nil, fmt.Errorf("lock control socket: %w", err)
	}

	info, err := os.Lstat(sockPath)
	if err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("control path %q is not a Unix socket", sockPath)
		}
		conn, dialErr := net.DialTimeout("unix", sockPath, 200*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			return nil, errors.New("another nashkan proxy is already running for this rules file")
		}
		if !errors.Is(dialErr, syscall.ECONNREFUSED) && !errors.Is(dialErr, os.ErrNotExist) {
			return nil, fmt.Errorf("check existing control socket: %w", dialErr)
		}
		if err := os.Remove(sockPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("remove stale control socket: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("inspect control socket: %w", err)
	}

	listener, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, fmt.Errorf("listen on control socket: %w", err)
	}
	if err := os.Chmod(sockPath, 0600); err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("secure control socket: %w", err)
	}
	return listener, nil
}

func controlHandler(p *proxy) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, p.status())
	})
	mux.HandleFunc("POST /reload", func(w http.ResponseWriter, _ *http.Request) {
		st, err := p.reload()
		code := http.StatusOK
		if err != nil {
			code = http.StatusUnprocessableEntity
		}
		writeJSON(w, code, st)
	})
	return mux
}

func writeJSON(w http.ResponseWriter, statusCode int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_ = json.NewEncoder(w).Encode(value)
}

func QueryStatus(ctx context.Context, rulesPath string) (Status, error) {
	return doControl(ctx, rulesPath, http.MethodGet, "/status", 0)
}

// QueryStatusLimited bounds the diagnostic response without changing status callers.
func QueryStatusLimited(ctx context.Context, rulesPath string) (Status, error) {
	return doControl(ctx, rulesPath, http.MethodGet, "/status", 64<<10)
}

func RequestReload(ctx context.Context, rulesPath string) (Status, error) {
	return doControl(ctx, rulesPath, http.MethodPost, "/reload", 0)
}

func doControl(ctx context.Context, rulesPath, method, path string, limit int64) (Status, error) {
	sockPath, err := ControlSocketPath(rulesPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Status{}, ErrProxyNotRunning
		}
		return Status{}, err
	}
	return requestControlLimited(ctx, sockPath, method, path, limit)
}

func requestControl(ctx context.Context, sockPath, method, path string) (Status, error) {
	return requestControlLimited(ctx, sockPath, method, path, 0)
}

func requestControlLimited(ctx context.Context, sockPath, method, path string, limit int64) (Status, error) {
	dir := filepath.Dir(sockPath)
	info, err := inspectControlDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return Status{}, ErrProxyNotRunning
	}
	if err != nil {
		return Status{}, err
	}
	if info.Mode().Perm() != 0700 {
		return Status{}, fmt.Errorf("control directory %q must have mode 0700", dir)
	}
	dialer := net.Dialer{Timeout: 500 * time.Millisecond}
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", sockPath)
		},
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{Transport: transport}
	req, err := http.NewRequestWithContext(ctx, method, "http://nashkan"+path, nil)
	if err != nil {
		return Status{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
			return Status{}, ErrProxyNotRunning
		}
		return Status{}, err
	}
	defer resp.Body.Close()

	var st Status
	var body io.Reader = resp.Body
	if limit > 0 {
		body = io.LimitReader(body, limit)
	}
	if err := json.NewDecoder(body).Decode(&st); err != nil {
		return Status{}, fmt.Errorf("decode proxy %s response: %w", path, err)
	}
	if resp.StatusCode == http.StatusUnprocessableEntity && st.LastError != "" {
		return st, fmt.Errorf("%s", st.LastError)
	}
	if resp.StatusCode != http.StatusOK {
		return st, fmt.Errorf("proxy %s returned %s", path, resp.Status)
	}
	return st, nil
}
