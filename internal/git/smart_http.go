package git

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// SmartHTTP bridges Go-authenticated Git Smart HTTP requests to git-http-backend.
type SmartHTTP struct {
	reposRoot   string
	backendPath string
}

// NewSmartHTTP locates git-http-backend and prepares a handler for reposRoot.
func NewSmartHTTP(reposRoot string) (*SmartHTTP, error) {
	absRoot, err := filepath.Abs(reposRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve repos root: %w", err)
	}
	backendPath, err := findHTTPBackend()
	if err != nil {
		return nil, err
	}
	return &SmartHTTP{reposRoot: absRoot, backendPath: backendPath}, nil
}

func findHTTPBackend() (string, error) {
	out, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		return "", fmt.Errorf("find git exec path: %w", err)
	}
	execPath := strings.TrimSpace(string(out))
	candidates := []string{
		filepath.Join(execPath, "git-http-backend"),
		filepath.Join(execPath, "git-http-backend.exe"),
	}
	for _, candidate := range candidates {
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("git-http-backend not found under %s", execPath)
}

// Serve proxies one Smart HTTP request for repoID. suffix is the part after
// /{owner}/{repo}.git, for example /info/refs or /git-upload-pack.
func (s *SmartHTTP) Serve(w http.ResponseWriter, r *http.Request, repoID, suffix, remoteUser string) error {
	if strings.ContainsAny(repoID, "/\\") || strings.Contains(repoID, "..") {
		return ErrInvalidRef
	}
	if !strings.HasPrefix(suffix, "/") {
		suffix = "/" + suffix
	}
	pathInfo := "/" + repoID + ".git" + suffix

	env := append(os.Environ(),
		"GIT_PROJECT_ROOT="+s.reposRoot,
		"GIT_HTTP_EXPORT_ALL=1",
		"PATH_INFO="+pathInfo,
		"REQUEST_METHOD="+r.Method,
		"QUERY_STRING="+r.URL.RawQuery,
		"CONTENT_TYPE="+r.Header.Get("Content-Type"),
		"REMOTE_USER="+remoteUser,
		"REMOTE_ADDR="+remoteIP(r.RemoteAddr),
		"SERVER_PROTOCOL="+r.Proto,
		"GIT_TERMINAL_PROMPT=0",
		"HTTP_GIT_PROTOCOL="+r.Header.Get("Git-Protocol"),
		"HTTP_CONTENT_ENCODING="+r.Header.Get("Content-Encoding"),
		"HTTP_ACCEPT="+r.Header.Get("Accept"),
		"HTTP_USER_AGENT="+r.Header.Get("User-Agent"),
		"HTTP_PRAGMA="+r.Header.Get("Pragma"),
	)
	if r.ContentLength >= 0 {
		env = append(env, "CONTENT_LENGTH="+strconv.FormatInt(r.ContentLength, 10))
	}
	if host, port, err := net.SplitHostPort(r.Host); err == nil {
		env = append(env, "SERVER_NAME="+host, "SERVER_PORT="+port)
	} else if r.Host != "" {
		env = append(env, "SERVER_NAME="+r.Host, "SERVER_PORT=443")
	}

	cmd := exec.CommandContext(r.Context(), s.backendPath)
	cmd.Env = env
	cmd.Dir = s.reposRoot
	cmd.Stdin = r.Body
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("git-http-backend stdout: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start git-http-backend: %w", err)
	}

	reader := bufio.NewReader(stdout)
	status := http.StatusOK
	headers := make(http.Header)
	for {
		line, readErr := reader.ReadString('\n')
		if readErr != nil && len(line) == 0 {
			_ = cmd.Wait()
			return fmt.Errorf("read CGI headers: %w (%s)", readErr, strings.TrimSpace(stderr.String()))
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if strings.EqualFold(key, "Status") {
			parts := strings.Fields(value)
			if len(parts) > 0 {
				if code, convErr := strconv.Atoi(parts[0]); convErr == nil {
					status = code
				}
			}
			continue
		}
		headers.Add(key, value)
	}

	for key, values := range headers {
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}
	w.WriteHeader(status)
	_, copyErr := io.Copy(w, reader)
	waitErr := cmd.Wait()
	if copyErr != nil {
		return fmt.Errorf("copy git response: %w", copyErr)
	}
	if waitErr != nil {
		return fmt.Errorf("git-http-backend failed: %w (%s)", waitErr, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func remoteIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err == nil {
		return host
	}
	return remoteAddr
}

// RepoDir returns the bare repository directory for a repository UUID.
func RepoDir(reposRoot, repoID string) string {
	return filepath.Join(reposRoot, repoID+".git")
}
