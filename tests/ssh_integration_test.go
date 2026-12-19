//go:build integration

package tests

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"nexora.dev/nexora/internal/sshgit"
)

func TestSSHGitIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "SSH", urlA)

	sshCfg := inst.cfg
	sshCfg.SSHListenAddr = "127.0.0.1:0"
	sshCfg.SSHHostKeyFile = filepath.Join(inst.cfg.DataDir, "ssh_host_ed25519_key")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sshSrv, err := sshgit.New(sshCfg, inst.db, logger)
	if err != nil {
		t.Fatalf("sshgit.New: %v", err)
	}
	sshAddr, err := sshSrv.Start(context.Background())
	if err != nil {
		t.Fatalf("ssh start: %v", err)
	}
	defer sshSrv.Close()
	if sshAddr == "" {
		t.Fatal("ssh server returned empty address")
	}

	alice := newSession(t)
	register(t, alice, inst.url, "alice", "password12345")
	aliceToken := createToken(t, alice, inst.url, "alice-git")
	var repo repoResponse
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repositories", map[string]any{
		"name": "project", "visibility": "public", "defaultBranch": "main",
	}, &repo); status != http.StatusCreated {
		t.Fatalf("create repo status = %d", status)
	}

	// Seed the repository over HTTPS.
	seed := filepath.Join(t.TempDir(), "seed")
	runGit(t, "", "init", "-b", "main", seed)
	runGit(t, seed, "config", "user.name", "Alice")
	runGit(t, seed, "config", "user.email", "alice@example.com")
	writeFile(t, filepath.Join(seed, "README.md"), "# SSH Test\n")
	runGit(t, seed, "add", "README.md")
	runGit(t, seed, "commit", "-m", "initial commit")
	runGit(t, seed, "remote", "add", "origin", withCredentials(repo.CloneURL, "alice", aliceToken))
	runGit(t, seed, "push", "-u", "origin", "main")

	// Generate client key, register it, and write an OpenSSH private key file.
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	authorized := string(ssh.MarshalAuthorizedKey(sshPub))
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/user/ssh-keys", map[string]any{
		"name": "integration", "publicKey": authorized,
	}, nil); status != http.StatusCreated {
		t.Fatalf("register ssh key status = %d", status)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}

	sshPath, err := exec.LookPath("ssh")
	if err != nil {
		for _, candidate := range []string{
			`C:\Program Files\Git\usr\bin\ssh.exe`,
			`C:\Windows\System32\OpenSSH\ssh.exe`,
		} {
			if _, statErr := os.Stat(candidate); statErr == nil {
				sshPath = candidate
				break
			}
		}
	}
	if sshPath == "" {
		t.Skip("ssh client binary is not available")
	}
	host, port, err := net.SplitHostPort(sshAddr)
	if err != nil {
		t.Fatal(err)
	}
	sshCmd := fmt.Sprintf(`"%s" -i "%s" -p %s -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o IdentitiesOnly=yes -o BatchMode=yes`,
		strings.ReplaceAll(sshPath, `\`, `/`), strings.ReplaceAll(keyPath, `\`, `/`), port)
	sshURL := fmt.Sprintf("ssh://git@%s:%s/alice/project.git", host, port)

	cloneDir := filepath.Join(t.TempDir(), "ssh-clone")
	runGitWithEnv(t, "", []string{"GIT_SSH_COMMAND=" + sshCmd}, "clone", "-q", sshURL, cloneDir)
	if data := readFile(t, filepath.Join(cloneDir, "README.md")); data != "# SSH Test\n" {
		t.Fatalf("SSH clone README = %q", data)
	}
	runGit(t, cloneDir, "config", "user.name", "Alice")
	runGit(t, cloneDir, "config", "user.email", "alice@example.com")
	writeFile(t, filepath.Join(cloneDir, "ssh.txt"), "pushed over ssh\n")
	runGit(t, cloneDir, "add", "ssh.txt")
	runGit(t, cloneDir, "commit", "-m", "ssh push")
	runGitWithEnv(t, cloneDir, []string{"GIT_SSH_COMMAND=" + sshCmd}, "push", "origin", "main")

	// The pushed commit must be visible through the normal HTTPS endpoint.
	verifyDir := filepath.Join(t.TempDir(), "verify")
	runGit(t, "", "clone", "-q", repo.CloneURL, verifyDir)
	if data := readFile(t, filepath.Join(verifyDir, "ssh.txt")); data != "pushed over ssh\n" {
		t.Fatalf("SSH push not visible: %q", data)
	}
	// Deploy keys: read-only can clone but not push; read/write can push.
	writeDeployKey := func(name string, readOnly bool) (string, string) {
		t.Helper()
		pubKey, privKey, keyErr := ed25519.GenerateKey(rand.Reader)
		if keyErr != nil {
			t.Fatal(keyErr)
		}
		sshKey, keyErr := ssh.NewPublicKey(pubKey)
		if keyErr != nil {
			t.Fatal(keyErr)
		}
		var created struct {
			ID string `json:"id"`
		}
		if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/deploy-keys", map[string]any{
			"name": name, "publicKey": string(ssh.MarshalAuthorizedKey(sshKey)), "readOnly": readOnly,
		}, &created); status != http.StatusCreated || created.ID == "" {
			t.Fatalf("create deploy key %s status=%d resp=%+v", name, status, created)
		}
		keyBlock, keyErr := ssh.MarshalPrivateKey(privKey, "")
		if keyErr != nil {
			t.Fatal(keyErr)
		}
		file := filepath.Join(t.TempDir(), "deploy_"+name)
		if keyErr := os.WriteFile(file, pem.EncodeToMemory(keyBlock), 0o600); keyErr != nil {
			t.Fatal(keyErr)
		}
		command := fmt.Sprintf(`"%s" -i "%s" -p %s -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o IdentitiesOnly=yes -o BatchMode=yes`,
			strings.ReplaceAll(sshPath, "\\", "/"), strings.ReplaceAll(file, "\\", "/"), port)
		return created.ID, command
	}
	readOnlyKeyID, readOnlyCmd := writeDeployKey("ci-read", true)
	deployClone := filepath.Join(t.TempDir(), "deploy-clone")
	runGitWithEnv(t, "", []string{"GIT_SSH_COMMAND=" + readOnlyCmd}, "clone", "-q", sshURL, deployClone)
	runGit(t, deployClone, "config", "user.name", "CI")
	runGit(t, deployClone, "config", "user.email", "ci@example.com")
	writeFile(t, filepath.Join(deployClone, "ci.txt"), "from deploy key")
	runGit(t, deployClone, "add", "ci.txt")
	runGit(t, deployClone, "commit", "-m", "ci push attempt")
	pushCmd := gitCommand(t, deployClone, "push", "origin", "main")
	pushCmd.Env = append(pushCmd.Env, "GIT_SSH_COMMAND="+readOnlyCmd)
	if out, err := pushCmd.CombinedOutput(); err == nil {
		t.Fatalf("read-only deploy key push unexpectedly succeeded:\n%s", out)
	}
	if status := doJSON(t, alice, http.MethodDelete, inst.url+"/api/v1/repos/alice/project/deploy-keys/"+readOnlyKeyID, nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete deploy key status = %d", status)
	}
	_, readWriteCmd := writeDeployKey("ci-write", false)
	runGitWithEnv(t, deployClone, []string{"GIT_SSH_COMMAND=" + readWriteCmd}, "push", "origin", "main")
	newVerify := filepath.Join(t.TempDir(), "verify-deploy")
	runGit(t, "", "clone", "-q", repo.CloneURL, newVerify)
	if data := readFile(t, filepath.Join(newVerify, "ci.txt")); data != "from deploy key" {
		t.Fatalf("deploy key push not visible: %q", data)
	}

}

func runGitWithEnv(t *testing.T, dir string, extraEnv []string, args ...string) string {
	t.Helper()
	cmd := gitCommand(t, dir, args...)
	cmd.Env = append(cmd.Env, extraEnv...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}
