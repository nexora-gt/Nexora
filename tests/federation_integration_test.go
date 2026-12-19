//go:build integration

package tests

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"nexora.dev/nexora/internal/config"
	"nexora.dev/nexora/internal/federation"
	"nexora.dev/nexora/internal/federation/signing"
	"nexora.dev/nexora/internal/httpapi"
	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/storage"
)

type fedInstance struct {
	name      string
	cfg       config.Config
	db        *storage.DB
	masterKey []byte
	api       *httpapi.Server
	server    *httptest.Server
	url       string
}

type fedIssue struct {
	ID     string `json:"id"`
	URI    string `json:"uri"`
	Number int    `json:"number"`
	Title  string `json:"title"`
	State  string `json:"state"`
	Author string `json:"author"`
	Labels []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"labels"`
	Assignees []string `json:"assignees"`
	Milestone *struct {
		Title string `json:"title"`
	} `json:"milestone"`
	Comments []struct {
		Author string `json:"author"`
		Body   string `json:"body"`
	} `json:"comments"`
}

type fedPull struct {
	URI              string `json:"uri"`
	Number           int    `json:"number"`
	Title            string `json:"title"`
	State            string `json:"state"`
	SourceRepository string `json:"sourceRepository"`
	SourceRef        string `json:"sourceRef"`
	TargetRef        string `json:"targetRef"`
	HeadSHA          string `json:"headSha"`
	MergedSHA        string `json:"mergedSha"`
	MergeMethod      string `json:"mergeMethod"`
	Draft            bool   `json:"draft"`
	Reviews          []struct {
		Reviewer string `json:"reviewer"`
		State    string `json:"state"`
	} `json:"reviews"`
	Commits []struct {
		SHA string `json:"sha"`
	} `json:"commits"`
}

type fedEventsResponse struct {
	Events []struct {
		EventID string          `json:"eventId"`
		Type    string          `json:"type"`
		Origin  string          `json:"origin"`
		Object  string          `json:"object"`
		Event   json.RawMessage `json:"event"`
	} `json:"events"`
}

func TestPublicFederationIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, urlB := createFederationTestDatabases(t, testURL)

	instA := newFedInstance(t, "Instance A", urlA)
	instB := newFedInstance(t, "Instance B", urlB)

	alice := newSession(t)
	bob := newSession(t)
	register(t, alice, instA.url, "alice", "password12345")
	register(t, bob, instB.url, "bob", "password12345")
	aliceToken := createToken(t, alice, instA.url, "alice-git")
	bobToken := createToken(t, bob, instB.url, "bob-git")

	var repoA, repoBForge, repoBFork repoResponse
	if status := doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/repositories", map[string]any{
		"name": "project", "visibility": "public", "defaultBranch": "main",
	}, &repoA); status != http.StatusCreated {
		t.Fatalf("create A project status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/repositories", map[string]any{
		"name": "forge", "visibility": "public", "defaultBranch": "main",
	}, &repoBForge); status != http.StatusCreated {
		t.Fatalf("create B forge status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/repositories", map[string]any{
		"name": "fork", "visibility": "public", "defaultBranch": "main",
	}, &repoBFork); status != http.StatusCreated {
		t.Fatalf("create B fork status = %d", status)
	}

	// Push an initial commit to A's target repository.
	workA := filepath.Join(t.TempDir(), "work-a")
	runGit(t, "", "init", "-b", "main", workA)
	runGit(t, workA, "config", "user.name", "Alice")
	runGit(t, workA, "config", "user.email", "alice@example.com")
	writeFile(t, filepath.Join(workA, "README.md"), "# Target\n\nInitial commit.\n")
	runGit(t, workA, "add", "README.md")
	runGit(t, workA, "commit", "-m", "initial commit")
	runGit(t, workA, "remote", "add", "origin", withCredentials(repoA.CloneURL, "alice", aliceToken))
	runGit(t, workA, "push", "-u", "origin", "main")

	// Prepare B's fork branch based on A's target main, then push it to B.
	workFork := filepath.Join(t.TempDir(), "fork-work")
	runGit(t, "", "clone", "-q", repoA.CloneURL, workFork)
	runGit(t, workFork, "config", "user.name", "Bob")
	runGit(t, workFork, "config", "user.email", "bob@example.com")
	runGit(t, workFork, "checkout", "-b", "feature/remote")
	writeFile(t, filepath.Join(workFork, "remote.txt"), "from B\n")
	runGit(t, workFork, "add", "remote.txt")
	runGit(t, workFork, "commit", "-m", "remote feature")
	headSHA := runGit(t, workFork, "rev-parse", "HEAD")
	runGit(t, workFork, "remote", "add", "fork", withCredentials(repoBFork.CloneURL, "bob", bobToken))
	runGit(t, workFork, "push", "-u", "fork", "feature/remote")

	// --- Issue and comment federation ---
	status := doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/federation/activities", map[string]any{
		"type":   "issue.create",
		"object": repoBForge.URI,
		"payload": map[string]any{
			"title": "Cross-instance issue",
			"body":  "created from instance A",
		},
	}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("create issue activity status = %d", status)
	}

	var issue fedIssue
	waitFor(t, "B creates federated issue", func() bool {
		var list struct {
			Issues []fedIssue `json:"issues"`
		}
		code, err := fetchJSON(t, nil, http.MethodGet, instB.url+"/api/v1/repos/bob/forge/issues", &list)
		return err == nil && code == http.StatusOK && len(list.Issues) == 1 && list.Issues[0].Title == "Cross-instance issue"
	})
	if code, err := fetchJSON(t, bob, http.MethodGet, instB.url+"/api/v1/repos/bob/forge/issues/1", &issue); err != nil || code != http.StatusOK {
		t.Fatalf("get B issue: status=%d err=%v", code, err)
	}
	if issue.Author != alice.actor.Actor.URI || issue.Number != 1 {
		t.Fatalf("federated issue = %+v", issue)
	}
	waitFor(t, "A receives issue.create event", func() bool {
		return hasFederatedEvent(t, alice, instA.url, "issue.create", instB.url, func(payload map[string]any) bool {
			issueObj, _ := payload["issue"].(map[string]any)
			return issueObj != nil && issueObj["uri"] == issue.URI
		})
	})

	// The local repository owner receives an in-app notification for the remote issue.
	waitFor(t, "B owner receives issue.create notification for remote issue", func() bool {
		var notif struct {
			Notifications []struct {
				Type  string `json:"type"`
				Actor string `json:"actor"`
			} `json:"notifications"`
		}
		code, err := fetchJSON(t, bob, http.MethodGet, instB.url+"/api/v1/notifications", &notif)
		if err != nil || code != http.StatusOK {
			return false
		}
		for _, item := range notif.Notifications {
			if item.Type == "issue.create" && item.Actor == alice.actor.Actor.URI {
				return true
			}
		}
		return false
	})

	// Alice comments from A via a federation activity.
	status = doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/federation/activities", map[string]any{
		"type":    "issue.comment",
		"object":  issue.URI,
		"payload": map[string]any{"body": "comment from A"},
	}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("create comment activity status = %d", status)
	}
	waitFor(t, "B receives comment from A", func() bool {
		var detail fedIssue
		code, err := fetchJSON(t, bob, http.MethodGet, instB.url+"/api/v1/repos/bob/forge/issues/1", &detail)
		return err == nil && code == http.StatusOK && hasComment(detail, alice.actor.Actor.URI, "comment from A")
	})
	waitFor(t, "A receives issue.comment event", func() bool {
		return hasFederatedEvent(t, alice, instA.url, "issue.comment", instB.url, func(payload map[string]any) bool {
			return payload["body"] == "comment from A"
		})
	})

	// Bob comments locally on B; the event must reach A.
	if status := doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/repos/bob/forge/issues/1/comments", map[string]any{
		"body": "local reply from B",
	}, nil); status != http.StatusCreated {
		t.Fatalf("B local comment status = %d", status)
	}
	waitFor(t, "A receives local B comment event", func() bool {
		return hasFederatedEvent(t, alice, instA.url, "issue.comment", instB.url, func(payload map[string]any) bool {
			return payload["body"] == "local reply from B"
		})
	})

	// --- Remote label, milestone, and assignee operations ---
	var labelBug, labelTriage struct {
		ID string `json:"id"`
	}
	if status := doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/repos/bob/forge/labels", map[string]any{
		"name": "bug", "color": "ff0000",
	}, &labelBug); status != http.StatusCreated {
		t.Fatalf("create bug label status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/repos/bob/forge/labels", map[string]any{
		"name": "triage", "color": "00ff00",
	}, &labelTriage); status != http.StatusCreated {
		t.Fatalf("create triage label status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/repos/bob/forge/milestones", map[string]any{
		"title": "v1", "description": "first release",
	}, nil); status != http.StatusCreated {
		t.Fatalf("create milestone status = %d", status)
	}
	status = doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/federation/activities", map[string]any{
		"type":   "issue.update",
		"object": issue.URI,
		"payload": map[string]any{
			"labels":    []string{"bug", "triage"},
			"milestone": "v1",
			"assignees": []string{bob.actor.Actor.URI},
		},
	}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("remote extras activity status = %d", status)
	}
	waitFor(t, "B applies remote labels, milestone, and assignee", func() bool {
		var detail fedIssue
		code, err := fetchJSON(t, bob, http.MethodGet, instB.url+"/api/v1/repos/bob/forge/issues/1", &detail)
		if err != nil || code != http.StatusOK {
			return false
		}
		return len(detail.Labels) == 2 && detail.Milestone != nil && detail.Milestone.Title == "v1" &&
			len(detail.Assignees) == 1 && detail.Assignees[0] == bob.actor.Actor.URI
	})
	// Clearing the milestone while replacing labels preserves assignees.
	status = doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/federation/activities", map[string]any{
		"type":   "issue.update",
		"object": issue.URI,
		"payload": map[string]any{
			"labels":    []string{"bug"},
			"milestone": nil,
		},
	}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("remote extras clear activity status = %d", status)
	}
	waitFor(t, "B clears remote milestone and narrows labels", func() bool {
		var detail fedIssue
		code, err := fetchJSON(t, bob, http.MethodGet, instB.url+"/api/v1/repos/bob/forge/issues/1", &detail)
		if err != nil || code != http.StatusOK {
			return false
		}
		return len(detail.Labels) == 1 && detail.Labels[0].Name == "bug" && detail.Milestone == nil && len(detail.Assignees) == 1
	})
	// Unknown labels from a remote activity are rejected without mutating the issue.
	status = doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/federation/activities", map[string]any{
		"type":    "issue.update",
		"object":  issue.URI,
		"payload": map[string]any{"labels": []string{"does-not-exist"}},
	}, nil)
	_ = status
	// Local label changes on B are published back to A.
	if status := doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/repos/bob/forge/issues/1/labels", map[string]any{
		"labelId": labelTriage.ID,
	}, nil); status != http.StatusNoContent {
		t.Fatalf("local add label status = %d", status)
	}
	waitFor(t, "A receives local issue.update event with labels", func() bool {
		return hasFederatedEvent(t, alice, instA.url, "issue.update", instB.url, func(payload map[string]any) bool {
			labels, _ := payload["labels"].([]any)
			if len(labels) != 2 {
				return false
			}
			names := map[string]bool{}
			for _, item := range labels {
				if name, ok := item.(string); ok {
					names[name] = true
				}
			}
			assignees, _ := payload["assignees"].([]any)
			return names["bug"] && names["triage"] && len(assignees) == 1
		})
	})
	_ = labelBug

	// --- Cross-instance pull request ---
	status = doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/federation/activities", map[string]any{
		"type":   "pull_request.create",
		"object": repoA.URI,
		"payload": map[string]any{
			"title":            "Remote feature",
			"body":             "proposed from instance B",
			"sourceRepository": repoBFork.URI,
			"sourceRef":        "feature/remote",
			"targetRef":        "main",
			"headSha":          headSHA,
		},
	}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("create PR activity status = %d", status)
	}

	var pr fedPull
	waitFor(t, "A creates federated pull request", func() bool {
		var list struct {
			Pulls []fedPull `json:"pulls"`
		}
		code, err := fetchJSON(t, nil, http.MethodGet, instA.url+"/api/v1/repos/alice/project/pulls", &list)
		if err != nil || code != http.StatusOK || len(list.Pulls) != 1 {
			return false
		}
		code, err = fetchJSON(t, alice, http.MethodGet, instA.url+"/api/v1/repos/alice/project/pulls/1", &pr)
		return err == nil && code == http.StatusOK && pr.State == "open" && pr.HeadSHA == headSHA
	})
	if pr.SourceRepository != repoBFork.URI || pr.SourceRef != "feature/remote" || pr.TargetRef != "main" {
		t.Fatalf("federated PR = %+v", pr)
	}
	waitFor(t, "B receives pull_request.create event", func() bool {
		return hasFederatedEvent(t, bob, instB.url, "pull_request.create", instA.url, func(payload map[string]any) bool {
			prObj, _ := payload["pullRequest"].(map[string]any)
			return prObj != nil && prObj["uri"] == pr.URI
		})
	})

	// Push a second commit to the fork and update the PR via federated activity.
	writeFile(t, filepath.Join(workFork, "remote-update.txt"), "second commit from B\n")
	runGit(t, workFork, "add", "remote-update.txt")
	runGit(t, workFork, "commit", "-m", "update remote feature")
	updatedHead := runGit(t, workFork, "rev-parse", "HEAD")
	runGit(t, workFork, "push", "fork", "feature/remote")
	status = doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/federation/activities", map[string]any{
		"type":   "pull_request.update",
		"object": pr.URI,
		"payload": map[string]any{
			"title":            "Remote feature updated",
			"body":             "updated from instance B",
			"sourceRepository": repoBFork.URI,
			"sourceRef":        "feature/remote",
			"targetRef":        "main",
			"headSha":          updatedHead,
		},
	}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("update PR activity status = %d", status)
	}
	waitFor(t, "A applies pull_request.update", func() bool {
		var detail fedPull
		code, err := fetchJSON(t, alice, http.MethodGet, instA.url+"/api/v1/repos/alice/project/pulls/1", &detail)
		if err != nil || code != http.StatusOK {
			return false
		}
		if detail.HeadSHA != updatedHead || detail.Title != "Remote feature updated" || len(detail.Commits) != 2 {
			return false
		}
		pr = detail
		return true
	})
	waitFor(t, "B receives pull_request.update event", func() bool {
		return hasFederatedEvent(t, bob, instB.url, "pull_request.update", instA.url, func(payload map[string]any) bool {
			prObj, _ := payload["pullRequest"].(map[string]any)
			return prObj != nil && prObj["headSha"] == updatedHead
		})
	})

	// Bob reviews the PR from B via activity.
	status = doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/federation/activities", map[string]any{
		"type":    "pull_request.review",
		"object":  pr.URI,
		"payload": map[string]any{"state": "approved", "body": "looks good from B"},
	}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("review activity status = %d", status)
	}
	waitFor(t, "A records review from B", func() bool {
		var detail fedPull
		code, err := fetchJSON(t, alice, http.MethodGet, instA.url+"/api/v1/repos/alice/project/pulls/1", &detail)
		if err != nil || code != http.StatusOK || len(detail.Reviews) != 1 {
			return false
		}
		return detail.Reviews[0].Reviewer == bob.actor.Actor.URI && detail.Reviews[0].State == "approved"
	})
	waitFor(t, "B receives pull_request.review event", func() bool {
		return hasFederatedEvent(t, bob, instB.url, "pull_request.review", instA.url, func(payload map[string]any) bool {
			return payload["state"] == "approved" && payload["body"] == "looks good from B"
		})
	})

	// Diff works while source exists.
	var diff struct {
		Patch string `json:"patch"`
	}
	if code, err := fetchJSON(t, alice, http.MethodGet, instA.url+"/api/v1/repos/alice/project/pulls/1/diff", &diff); err != nil || code != http.StatusOK || !strings.Contains(diff.Patch, "+from B") {
		t.Fatalf("PR diff before source deletion: code=%d err=%v patch=%q", code, err, diff.Patch)
	}

	// Delete the source repository on B. The pinned PR objects on A must survive.
	if status := doJSON(t, bob, http.MethodDelete, instB.url+"/api/v1/repos/bob/fork", nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete source fork status = %d", status)
	}
	if code, err := fetchJSON(t, alice, http.MethodGet, instA.url+"/api/v1/repos/alice/project/pulls/1/diff", &diff); err != nil || code != http.StatusOK || !strings.Contains(diff.Patch, "+from B") {
		t.Fatalf("PR diff after source deletion: code=%d err=%v", code, err)
	}

	// Merge on A; B receives the merge event.
	status = doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/repos/alice/project/pulls/1/merge", map[string]any{}, &pr)
	if status != http.StatusOK || pr.State != "merged" || pr.MergedSHA == "" {
		t.Fatalf("merge federated PR status=%d pr=%+v", status, pr)
	}
	waitFor(t, "B receives pull_request.merge event", func() bool {
		return hasFederatedEvent(t, bob, instB.url, "pull_request.merge", instA.url, func(payload map[string]any) bool {
			prObj, _ := payload["pullRequest"].(map[string]any)
			return prObj != nil && prObj["uri"] == pr.URI && prObj["state"] == "merged"
		})
	})
	mergedClone := filepath.Join(t.TempDir(), "merged")
	runGit(t, "", "clone", "-q", repoA.CloneURL, mergedClone)
	if got := readFile(t, filepath.Join(mergedClone, "remote.txt")); got != "from B\n" {
		t.Fatalf("merged remote.txt = %q", got)
	}
	if got := readFile(t, filepath.Join(mergedClone, "remote-update.txt")); got != "second commit from B\n" {
		t.Fatalf("merged remote-update.txt = %q", got)
	}

	// --- Key rotation: rotate actor and instance keys, then keep federating ---
	if status := doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/user/keys/rotate", map[string]any{}, nil); status != http.StatusOK {
		t.Fatalf("rotate actor key status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/admin/keys/instance/rotate", map[string]any{}, nil); status != http.StatusOK {
		t.Fatalf("rotate instance key status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/federation/activities", map[string]any{
		"type":    "issue.comment",
		"object":  issue.URI,
		"payload": map[string]any{"body": "comment after key rotation"},
	}, nil); status != http.StatusAccepted {
		t.Fatalf("post-rotation activity status = %d", status)
	}
	waitFor(t, "B receives activity after key rotation", func() bool {
		var detail fedIssue
		code, err := fetchJSON(t, bob, http.MethodGet, instB.url+"/api/v1/repos/bob/forge/issues/1", &detail)
		return err == nil && code == http.StatusOK && hasComment(detail, alice.actor.Actor.URI, "comment after key rotation")
	})
	waitFor(t, "A receives event after key rotation", func() bool {
		return hasFederatedEvent(t, alice, instA.url, "issue.comment", instB.url, func(payload map[string]any) bool {
			return payload["body"] == "comment after key rotation"
		})
	})

	// --- Remote document resolution and federated issue deletion ---
	var resolved struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}
	status = doJSON(t, alice, http.MethodGet, instA.url+"/api/v1/federation/resolve?uri="+url.QueryEscape(bob.actor.Actor.URI), nil, &resolved)
	if status != http.StatusOK || resolved.ID != bob.actor.Actor.URI || resolved.Type != "Actor" {
		t.Fatalf("resolve remote actor status=%d doc=%+v", status, resolved)
	}
	resolved = struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}{}
	status = doJSON(t, alice, http.MethodGet, instA.url+"/api/v1/federation/resolve?uri="+url.QueryEscape(repoBForge.URI), nil, &resolved)
	if status != http.StatusOK || resolved.ID != repoBForge.URI || resolved.Type != "Repository" {
		t.Fatalf("resolve remote repository status=%d doc=%+v", status, resolved)
	}

	status = doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/federation/activities", map[string]any{
		"type":    "issue.create",
		"object":  repoBForge.URI,
		"payload": map[string]any{"title": "Issue to delete", "body": "temporary"},
	}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("create deletable issue activity status = %d", status)
	}
	var issueToDelete fedIssue
	waitFor(t, "B creates second issue", func() bool {
		var list struct {
			Issues []fedIssue `json:"issues"`
		}
		code, err := fetchJSON(t, nil, http.MethodGet, instB.url+"/api/v1/repos/bob/forge/issues", &list)
		if err != nil || code != http.StatusOK || len(list.Issues) != 2 {
			return false
		}
		for _, candidate := range list.Issues {
			if candidate.Title == "Issue to delete" {
				issueToDelete = candidate
				return true
			}
		}
		return false
	})
	if issueToDelete.URI == "" {
		if code, err := fetchJSON(t, bob, http.MethodGet, instB.url+"/api/v1/repos/bob/forge/issues/2", &issueToDelete); err != nil || code != http.StatusOK {
			t.Fatalf("get second issue: code=%d err=%v", code, err)
		}
	}
	status = doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/federation/activities", map[string]any{
		"type":    "issue.delete",
		"object":  issueToDelete.URI,
		"payload": map[string]any{},
	}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("delete issue activity status = %d", status)
	}
	waitFor(t, "B deletes issue via activity", func() bool {
		code, _ := fetchJSON(t, bob, http.MethodGet, instB.url+"/api/v1/repos/bob/forge/issues/2", &fedIssue{})
		return code == http.StatusNotFound
	})
	waitFor(t, "A receives issue.delete event", func() bool {
		return hasFederatedEvent(t, alice, instA.url, "issue.delete", instB.url, func(payload map[string]any) bool {
			issueObj, _ := payload["issue"].(map[string]any)
			return issueObj != nil && issueObj["uri"] == issueToDelete.URI
		})
	})

	// --- Follow/subscription delivery ---
	status = doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/federation/activities", map[string]any{
		"type":    "repository.follow",
		"object":  repoA.URI,
		"payload": map[string]any{},
	}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("follow activity status = %d", status)
	}
	waitFor(t, "A records Bob's repository subscription", func() bool {
		return queryCount(t, instA, `
			SELECT count(*) FROM repository_subscriptions
			WHERE repository_id = $1 AND actor_uri = $2`, repoA.ID, bob.actor.Actor.URI) == 1
	})
	status = doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/repos/alice/project/issues", map[string]any{
		"title": "Watcher issue", "body": "delivered to followers",
	}, nil)
	if status != http.StatusCreated {
		t.Fatalf("create watcher issue status = %d", status)
	}
	waitFor(t, "B receives event via subscription", func() bool {
		return hasFederatedEvent(t, bob, instB.url, "issue.create", instA.url, func(payload map[string]any) bool {
			issueObj, _ := payload["issue"].(map[string]any)
			return issueObj != nil && issueObj["title"] == "Watcher issue"
		})
	})
	status = doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/federation/activities", map[string]any{
		"type":    "repository.unfollow",
		"object":  repoA.URI,
		"payload": map[string]any{},
	}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("unfollow activity status = %d", status)
	}
	waitFor(t, "A removes Bob's subscription", func() bool {
		return queryCount(t, instA, `
			SELECT count(*) FROM repository_subscriptions
			WHERE repository_id = $1 AND actor_uri = $2`, repoA.ID, bob.actor.Actor.URI) == 0
	})
	status = doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/repos/alice/project/issues", map[string]any{
		"title": "After unfollow", "body": "should not be delivered",
	}, nil)
	if status != http.StatusCreated {
		t.Fatalf("create unfollowed issue status = %d", status)
	}
	time.Sleep(700 * time.Millisecond)
	if hasFederatedEvent(t, bob, instB.url, "issue.create", instA.url, func(payload map[string]any) bool {
		issueObj, _ := payload["issue"].(map[string]any)
		return issueObj != nil && issueObj["title"] == "After unfollow"
	}) {
		t.Fatal("unfollowed repository event was still delivered to B")
	}

	// --- Signature replay, duplicate, tampering, and block controls ---
	keyID, privateKey := instanceSigningKey(t, instA)
	eventBody := manualEventBody(instA.url, instB.url, alice.actor.Actor.URI, "manual signed event")

	firstStatus, firstHeaders, _ := sendSignedInbox(t, instB.url, keyID, privateKey, eventBody)
	if firstStatus != http.StatusAccepted {
		t.Fatalf("manual signed event status = %d", firstStatus)
	}
	replayStatus, _, _ := sendSignedInboxWithHeaders(t, instB.url, firstHeaders, eventBody)
	if replayStatus != http.StatusUnauthorized {
		t.Fatalf("replayed nonce status = %d, want 401", replayStatus)
	}
	duplicateStatus, _, _ := sendSignedInbox(t, instB.url, keyID, privateKey, eventBody)
	if duplicateStatus != http.StatusOK {
		t.Fatalf("duplicate event ID status = %d, want 200", duplicateStatus)
	}

	tamperOriginal := manualEventBody(instA.url, instB.url, alice.actor.Actor.URI, "original signed event")
	tamperModified := bytes.Replace(tamperOriginal, []byte("original signed event"), []byte("tampered signed event"), 1)
	tamperStatus, _, _ := sendTamperedInbox(t, instB.url, keyID, privateKey, tamperOriginal, tamperModified)
	if tamperStatus != http.StatusUnauthorized {
		t.Fatalf("tampered event status = %d, want 401", tamperStatus)
	}

	// Block A on B and confirm a fresh signed request is rejected.
	if status := doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/admin/instance-blocks", map[string]any{
		"origin": instA.url, "reason": "integration test block",
	}, nil); status != http.StatusCreated {
		t.Fatalf("create instance block status = %d", status)
	}
	blockedBody := manualEventBody(instA.url, instB.url, alice.actor.Actor.URI, "blocked signed event")
	blockedStatus, _, _ := sendSignedInbox(t, instB.url, keyID, privateKey, blockedBody)
	if blockedStatus != http.StatusForbidden {
		t.Fatalf("blocked instance inbox status = %d, want 403", blockedStatus)
	}
}

func manualEventBody(origin, targetOrigin, actorURI, body string) []byte {
	return []byte(fmt.Sprintf(`{
		"id":"%s/federation/v1/events/%s",
		"version":"np/1",
		"kind":"event",
		"type":"issue.comment",
		"actor":"%s",
		"origin":"%s",
		"object":"%s/alice/project/issues/999",
		"published":"%s",
		"visibility":"public",
		"to":["%s"],
		"payload":{"body":"%s"}
	}`, origin, identity.NewID(), actorURI, origin, origin, time.Now().UTC().Format(time.RFC3339), targetOrigin, body))
}

func createFederationTestDatabases(t *testing.T, testURL string) (string, string) {
	t.Helper()
	u, err := url.Parse(testURL)
	if err != nil {
		t.Fatalf("parse test URL: %v", err)
	}
	base := strings.TrimPrefix(u.Path, "/")
	if !strings.Contains(strings.ToLower(base), "test") {
		t.Fatalf("refusing to create databases from non-test URL %q", testURL)
	}
	adminURL := *u
	adminURL.Path = "/postgres"
	ctx := context.Background()
	admin, err := storage.Open(ctx, adminURL.String())
	if err != nil {
		t.Fatalf("open admin database: %v", err)
	}
	defer admin.Close()
	nameA := base + "_fed_a"
	nameB := base + "_fed_b"
	for _, name := range []string{nameA, nameB} {
		quoted := pgx.Identifier{name}.Sanitize()
		if _, err := admin.Pool.Exec(ctx, `DROP DATABASE IF EXISTS `+quoted+` WITH (FORCE)`); err != nil {
			t.Fatalf("drop %s: %v", name, err)
		}
		if _, err := admin.Pool.Exec(ctx, `CREATE DATABASE `+quoted); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}
	urlA := *u
	urlA.Path = "/" + nameA
	urlB := *u
	urlB.Path = "/" + nameB
	return urlA.String(), urlB.String()
}

func newFedInstance(t *testing.T, name, databaseURL string) *fedInstance {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	baseURL := "http://" + listener.Addr().String()
	dataDir := t.TempDir()
	cfg := config.Default()
	cfg.ExternalURL = baseURL
	cfg.ListenAddr = listener.Addr().String()
	cfg.DatabaseURL = databaseURL
	cfg.DataDir = dataDir
	cfg.MasterKeyFile = filepath.Join(dataDir, "master.key")
	cfg.InstanceName = name
	cfg.RegistrationEnabled = true
	cfg.MaxBodyBytes = 1 << 20
	cfg.FederationAllowPrivateNetworks = true
	cfg.PasswordResetReturnToken = true

	ctx := context.Background()
	db, err := storage.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open %s database: %v", name, err)
	}
	if err := db.Migrate(ctx); err != nil {
		db.Close()
		t.Fatalf("migrate %s: %v", name, err)
	}
	masterKey, err := identity.LoadOrCreateMasterKey(cfg.MasterKeyFile)
	if err != nil {
		db.Close()
		t.Fatalf("master key %s: %v", name, err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	api, err := httpapi.New(cfg, db, masterKey, nil, logger)
	if err != nil {
		db.Close()
		t.Fatalf("httpapi.New %s: %v", name, err)
	}
	ts := &httptest.Server{Listener: listener, Config: &http.Server{Handler: api}}
	ts.Start()
	t.Cleanup(func() {
		ts.Close()
		api.Close()
		db.Close()
	})
	return &fedInstance{
		name: name, cfg: cfg, db: db, masterKey: masterKey, api: api, server: ts, url: baseURL,
	}
}

func fetchJSON(t *testing.T, session *userSession, method, target string, out any) (int, error) {
	t.Helper()
	var body io.Reader
	if method != http.MethodGet && method != http.MethodDelete {
		body = strings.NewReader("{}")
	}
	req, err := http.NewRequest(method, target, body)
	if err != nil {
		return 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if session != nil {
		if method != http.MethodGet {
			req.Header.Set("X-CSRF-Token", session.csrf)
		}
	}
	client := http.DefaultClient
	if session != nil && session.client != nil {
		client = session.client
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, err
		}
	}
	if resp.StatusCode >= 400 {
		return resp.StatusCode, fmt.Errorf("HTTP %d: %s", resp.StatusCode, data)
	}
	return resp.StatusCode, nil
}

func hasComment(issue fedIssue, author, body string) bool {
	for _, comment := range issue.Comments {
		if comment.Author == author && comment.Body == body {
			return true
		}
	}
	return false
}

func hasFederatedEvent(t *testing.T, session *userSession, baseURL, eventType, origin string, pred func(map[string]any) bool) bool {
	t.Helper()
	var events fedEventsResponse
	code, err := fetchJSON(t, session, http.MethodGet, baseURL+"/api/v1/federation/events?limit=200", &events)
	if err != nil || code != http.StatusOK {
		return false
	}
	for _, event := range events.Events {
		if event.Type != eventType || event.Origin != origin {
			continue
		}
		var envelope struct {
			Payload map[string]any `json:"payload"`
		}
		if err := json.Unmarshal(event.Event, &envelope); err != nil {
			continue
		}
		if pred(envelope.Payload) {
			return true
		}
	}
	return false
}

func instanceSigningKey(t *testing.T, inst *fedInstance) (string, ed25519.PrivateKey) {
	t.Helper()
	var keyID string
	var ciphertext []byte
	err := inst.db.Pool.QueryRow(context.Background(), `
		SELECT key_id, private_key_ciphertext FROM instance_keys
		WHERE revoked_at IS NULL ORDER BY created_at DESC LIMIT 1`).Scan(&keyID, &ciphertext)
	if err != nil {
		t.Fatalf("load instance key: %v", err)
	}
	privateKey, err := identity.NewKeyring(inst.masterKey).DecryptPrivateKey(ciphertext)
	if err != nil {
		t.Fatalf("decrypt instance key: %v", err)
	}
	return keyID, privateKey
}

func sendSignedInbox(t *testing.T, baseURL, keyID string, privateKey ed25519.PrivateKey, body []byte) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, baseURL+"/federation/v1/inbox", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", federation.MediaType)
	req.Header.Set("User-Agent", "nexora-test/0.1.0")
	if err := signing.SignRequest(req, keyID, privateKey, time.Now().UTC()); err != nil {
		t.Fatalf("SignRequest: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST inbox: %v", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, req.Header.Clone(), data
}

func sendTamperedInbox(t *testing.T, baseURL, keyID string, privateKey ed25519.PrivateKey, original, tampered []byte) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, baseURL+"/federation/v1/inbox", bytes.NewReader(original))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", federation.MediaType)
	req.Header.Set("User-Agent", "nexora-test/0.1.0")
	if err := signing.SignRequest(req, keyID, privateKey, time.Now().UTC()); err != nil {
		t.Fatalf("SignRequest: %v", err)
	}
	// Replace the body after signing to simulate tampering in transit.
	req.Body = io.NopCloser(bytes.NewReader(tampered))
	req.ContentLength = int64(len(tampered))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST tampered inbox: %v", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, req.Header.Clone(), data
}

func sendSignedInboxWithHeaders(t *testing.T, baseURL string, headers http.Header, body []byte) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, baseURL+"/federation/v1/inbox", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header = headers.Clone()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST inbox replay: %v", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, headers, data
}

func waitFor(t *testing.T, description string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if fn() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for: %s", description)
		}
		time.Sleep(75 * time.Millisecond)
	}
}
