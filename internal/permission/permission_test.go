package permission

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type permissionVector struct {
	Cases []struct {
		Name                 string `json:"name"`
		Role                 string `json:"role"`
		RepositoryVisibility string `json:"repositoryVisibility"`
		Action               string `json:"action"`
		Allowed              bool   `json:"allowed"`
	} `json:"cases"`
}

func TestPermissionMatrixVector(t *testing.T) {
	path := filepath.Join("..", "..", "protocol", "np", "v1", "test-vectors", "permission-matrix.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var vector permissionVector
	if err := json.Unmarshal(data, &vector); err != nil {
		t.Fatal(err)
	}
	for _, tc := range vector.Cases {
		got := Allowed(Role(tc.Role), tc.RepositoryVisibility, tc.Action)
		if got != tc.Allowed {
			t.Errorf("%s: Allowed(%q, %q, %q) = %v, want %v", tc.Name, tc.Role, tc.RepositoryVisibility, tc.Action, got, tc.Allowed)
		}
	}
}

func TestRoleRanking(t *testing.T) {
	if !RoleOwner.AtLeast(RoleAdmin) || !RoleAdmin.AtLeast(RoleWrite) || !RoleWrite.AtLeast(RoleRead) {
		t.Fatal("role ranking is incorrect")
	}
	if RoleRead.CanWrite() {
		t.Fatal("read must not write")
	}
	if RoleAdmin.CanAdmin(false) {
		t.Fatal("remote actor must never be admin")
	}
	if !RoleOwner.CanAdmin(true) {
		t.Fatal("local owner must be admin")
	}
}
