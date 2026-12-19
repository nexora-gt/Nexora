package sshgit

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"nexora.dev/nexora/internal/config"
	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
	"nexora.dev/nexora/internal/webhook"
)

// Server exposes Git Smart protocol commands over SSH using per-user SSH keys.
type Server struct {
	cfg        config.Config
	db         *storage.DB
	actors     *identity.Store
	repos      *repository.Service
	webhooks   *webhook.Service
	hostSigner ssh.Signer
	logger     *slog.Logger

	listener net.Listener
	cancel   context.CancelFunc
	wg       sync.WaitGroup
}

func New(cfg config.Config, db *storage.DB, logger *slog.Logger) (*Server, error) {
	if logger == nil {
		logger = slog.Default()
	}
	signer, err := loadOrCreateHostKey(cfg.SSHHostKeyFile)
	if err != nil {
		return nil, fmt.Errorf("load SSH host key: %w", err)
	}
	actors := identity.NewStore(db)
	return &Server{
		cfg:        cfg,
		db:         db,
		actors:     actors,
		repos:      repository.NewService(db, cfg, actors),
		webhooks:   webhook.NewService(db, cfg, logger),
		hostSigner: signer,
		logger:     logger,
	}, nil
}

func loadOrCreateHostKey(path string) (ssh.Signer, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		signer, parseErr := ssh.ParsePrivateKey(data)
		if parseErr != nil {
			return nil, fmt.Errorf("parse host key: %w", parseErr)
		}
		return signer, nil
	}
	if !os.IsNotExist(err) {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	block, err := ssh.MarshalPrivateKey(privateKey, "")
	if err != nil {
		return nil, err
	}
	pemBytes := pem.EncodeToMemory(block)
	if err := os.WriteFile(path, pemBytes, 0o600); err != nil {
		return nil, err
	}
	_ = os.Chmod(path, 0o600)
	return ssh.NewSignerFromKey(privateKey)
}

// Start begins accepting SSH connections. It returns the bound address, or an
// empty string when SSH is disabled with an empty ssh_listen_addr.
func (s *Server) Start(parent context.Context) (string, error) {
	if strings.TrimSpace(s.cfg.SSHListenAddr) == "" {
		return "", nil
	}
	listener, err := net.Listen("tcp", s.cfg.SSHListenAddr)
	if err != nil {
		return "", fmt.Errorf("listen SSH: %w", err)
	}
	ctx, cancel := context.WithCancel(parent)
	s.listener = listener
	s.cancel = cancel
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.acceptLoop(ctx, listener)
	}()
	s.logger.Info("nexora ssh listening", "addr", listener.Addr().String())
	return listener.Addr().String(), nil
}

func (s *Server) Close() {
	if s.cancel != nil {
		s.cancel()
	}
	if s.listener != nil {
		_ = s.listener.Close()
	}
	s.wg.Wait()
}

func (s *Server) acceptLoop(ctx context.Context, listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.logger.Warn("SSH accept failed", "error", err)
			continue
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.handleConn(ctx, conn)
		}()
	}
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	serverConfig := &ssh.ServerConfig{
		PublicKeyCallback: s.publicKeyCallback,
	}
	serverConfig.AddHostKey(s.hostSigner)

	sshConn, chans, reqs, err := ssh.NewServerConn(conn, serverConfig)
	if err != nil {
		s.logger.Debug("SSH handshake failed", "error", err)
		return
	}
	defer sshConn.Close()
	go ssh.DiscardRequests(reqs)

	for newChannel := range chans {
		if newChannel.ChannelType() != "session" {
			_ = newChannel.Reject(ssh.UnknownChannelType, "only session channels are supported")
			continue
		}
		channel, requests, err := newChannel.Accept()
		if err != nil {
			continue
		}
		var perms *ssh.Permissions
		if sshConn.Permissions != nil {
			perms = sshConn.Permissions
		}
		go s.handleSession(ctx, channel, requests, perms)
	}
}

func (s *Server) publicKeyCallback(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
	fingerprint := ssh.FingerprintSHA256(key)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var actorID, actorURI, username string
	err := s.db.Pool.QueryRow(ctx, `
		SELECT a.id::text, a.uri, a.username
		FROM ssh_keys k
		JOIN actors a ON a.id = k.actor_id
		WHERE k.fingerprint = $1 AND k.revoked_at IS NULL
		  AND a.deleted_at IS NULL AND a.kind = 'local'`, fingerprint,
	).Scan(&actorID, &actorURI, &username)
	if err != nil {
		var deployRepo, deployKey string
		var readOnly bool
		deployErr := s.db.Pool.QueryRow(ctx, `
			SELECT d.repository_id::text, d.id::text, d.read_only
			FROM deploy_keys d
			JOIN repositories r ON r.id = d.repository_id
			WHERE d.fingerprint = $1 AND r.deleted_at IS NULL`, fingerprint,
		).Scan(&deployRepo, &deployKey, &readOnly)
		if deployErr != nil {
			return nil, errors.New("unknown or revoked SSH key")
		}
		_, _ = s.db.Pool.Exec(ctx, `UPDATE deploy_keys SET last_used_at = now() WHERE id = $1`, deployKey)
		readOnlyFlag := "0"
		if readOnly {
			readOnlyFlag = "1"
		}
		return &ssh.Permissions{Extensions: map[string]string{
			"actor_id":         "",
			"deploy_repo_id":   deployRepo,
			"deploy_key_id":    deployKey,
			"deploy_read_only": readOnlyFlag,
		}}, nil
	}
	_, _ = s.db.Pool.Exec(ctx, `UPDATE ssh_keys SET last_used_at = now() WHERE fingerprint = $1`, fingerprint)
	return &ssh.Permissions{Extensions: map[string]string{
		"actor_id":  actorID,
		"actor_uri": actorURI,
		"username":  username,
	}}, nil
}

type envRequest struct {
	Name  string
	Value string
}

type execRequest struct {
	Command string
}

type exitStatus struct {
	Status uint32
}

func (s *Server) handleSession(ctx context.Context, channel ssh.Channel, requests <-chan *ssh.Request, perms *ssh.Permissions) {
	defer channel.Close()
	var env []string
	for req := range requests {
		switch req.Type {
		case "env":
			var payload envRequest
			if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
				_ = req.Reply(false, nil)
				continue
			}
			if allowedEnv(payload.Name) {
				env = append(env, payload.Name+"="+payload.Value)
			}
			_ = req.Reply(true, nil)
		case "exec":
			var payload execRequest
			if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
				_ = req.Reply(false, nil)
				continue
			}
			_ = req.Reply(true, nil)
			status := s.runGitCommand(ctx, channel, payload.Command, env, perms)
			_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(exitStatus{Status: uint32(status)}))
			return
		default:
			_ = req.Reply(false, nil)
		}
	}
}

func allowedEnv(name string) bool {
	return name == "GIT_PROTOCOL" || name == "LANG" || strings.HasPrefix(name, "LC_")
}

func (s *Server) runGitCommand(ctx context.Context, channel ssh.Channel, command string, env []string, perms *ssh.Permissions) int {
	service, repoPath, err := parseGitCommand(command)
	if err != nil {
		fmt.Fprintf(channel.Stderr(), "nexora-ssh: %v\n", err)
		return 1
	}
	owner, repoName, err := parseRepoPath(repoPath)
	if err != nil {
		fmt.Fprintln(channel.Stderr(), "nexora-ssh: repository not found or access denied")
		return 1
	}
	actorID := ""
	deployRepoID := ""
	deployKeyID := ""
	deployReadOnly := false
	if perms != nil {
		actorID = perms.Extensions["actor_id"]
		deployRepoID = perms.Extensions["deploy_repo_id"]
		deployKeyID = perms.Extensions["deploy_key_id"]
		deployReadOnly = perms.Extensions["deploy_read_only"] == "1"
	}
	repo, err := s.repos.GetByOwnerName(ctx, s.db.Pool, owner, repoName)
	if err != nil {
		fmt.Fprintln(channel.Stderr(), "nexora-ssh: repository not found or access denied")
		return 1
	}
	var actor identity.Actor
	if deployRepoID != "" {
		if repo.ID != deployRepoID {
			fmt.Fprintln(channel.Stderr(), "nexora-ssh: repository not found or access denied")
			return 1
		}
		if service == "receive-pack" && deployReadOnly {
			fmt.Fprintln(channel.Stderr(), "nexora-ssh: deploy key is read-only")
			return 1
		}
		actor = identity.Actor{Username: "deploy-key", URI: "deploy-key:" + deployKeyID, Kind: "deploy"}
	} else {
		actor, err = s.actors.GetActorByID(ctx, s.db.Pool, actorID)
		if err != nil || actor.Kind != "local" {
			fmt.Fprintln(channel.Stderr(), "nexora-ssh: authentication required")
			return 1
		}
		if service == "receive-pack" {
			if _, err := s.repos.AuthorizeWrite(ctx, repo, &actor); err != nil {
				fmt.Fprintln(channel.Stderr(), "nexora-ssh: write access denied")
				return 1
			}
		} else {
			if _, err := s.repos.AuthorizeRead(ctx, repo, &actor); err != nil {
				fmt.Fprintln(channel.Stderr(), "nexora-ssh: read access denied")
				return 1
			}
		}
	}
	repoDir := s.repos.RepoDir(repo.ID)
	cmd := exec.CommandContext(ctx, "git", service, repoDir)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	cmd.Env = append(cmd.Env, env...)
	cmd.Stdin = channel
	cmd.Stdout = channel
	cmd.Stderr = channel.Stderr()
	var beforeRefs map[string]string
	if service == "receive-pack" {
		beforeRefs = webhook.SnapshotRefs(context.Background(), s.repos.BareRepo(repo.ID))
	}
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode()
		}
		fmt.Fprintf(channel.Stderr(), "nexora-ssh: git %s failed: %v\n", service, err)
		return 1
	}
	if service == "receive-pack" {
		afterRefs := webhook.SnapshotRefs(context.Background(), s.repos.BareRepo(repo.ID))
		if updates := webhook.DiffRefs(beforeRefs, afterRefs); len(updates) > 0 {
			if err := s.webhooks.PushEvent(context.Background(), repo, actor.URI, updates); err != nil {
				s.logger.Error("enqueue push webhook event", "repo", repo.URI, "error", err)
			}
		}
	}
	return 0
}

func parseGitCommand(command string) (service, repoPath string, err error) {
	command = strings.TrimSpace(command)
	prefixes := []struct {
		prefix  string
		service string
	}{
		{"git-upload-pack ", "upload-pack"},
		{"git upload-pack ", "upload-pack"},
		{"git-receive-pack ", "receive-pack"},
		{"git receive-pack ", "receive-pack"},
	}
	for _, entry := range prefixes {
		if !strings.HasPrefix(command, entry.prefix) {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(command, entry.prefix))
		if rest == "" {
			return "", "", errors.New("missing repository path")
		}
		if strings.HasPrefix(rest, "'") && strings.HasSuffix(rest, "'") && len(rest) >= 2 {
			rest = rest[1 : len(rest)-1]
		} else if strings.HasPrefix(rest, `"`) && strings.HasSuffix(rest, `"`) {
			unquoted, unquoteErr := strconv.Unquote(rest)
			if unquoteErr != nil {
				return "", "", errors.New("invalid repository path quoting")
			}
			rest = unquoted
		}
		if strings.ContainsAny(rest, " \t\r\n\x00") {
			return "", "", errors.New("invalid repository path")
		}
		return entry.service, rest, nil
	}
	return "", "", errors.New("unsupported SSH command")
}

func parseRepoPath(raw string) (owner, name string, err error) {
	raw = strings.TrimSpace(raw)
	if strings.ContainsAny(raw, "\\\x00") || strings.Contains(raw, "..") {
		return "", "", errors.New("invalid repository path")
	}
	raw = strings.TrimPrefix(raw, "/")
	raw = strings.TrimSuffix(raw, ".git")
	parts := strings.Split(raw, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", errors.New("invalid repository path")
	}
	owner, err = identity.NormalizeUsername(parts[0])
	if err != nil {
		return "", "", err
	}
	name, err = identity.NormalizeRepositoryName(parts[1])
	if err != nil {
		return "", "", err
	}
	return owner, name, nil
}
