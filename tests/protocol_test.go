package tests

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v5"
)

func loadSchema(t *testing.T, name string) *jsonschema.Schema {
	t.Helper()
	path := filepath.Join("..", "protocol", "np", "v1", "schema", name)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read schema %s: %v", name, err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.Draft = jsonschema.Draft2020
	if err := compiler.AddResource(name, bytes.NewReader(data)); err != nil {
		t.Fatalf("add schema %s: %v", name, err)
	}
	schema, err := compiler.Compile(name)
	if err != nil {
		t.Fatalf("compile schema %s: %v", name, err)
	}
	return schema
}

func validateVector(t *testing.T, schema *jsonschema.Schema, vectorName string, wantValid bool) {
	t.Helper()
	path := filepath.Join("..", "protocol", "np", "v1", "test-vectors", vectorName)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read vector %s: %v", vectorName, err)
	}
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatalf("parse vector %s: %v", vectorName, err)
	}
	err = schema.Validate(value)
	if wantValid && err != nil {
		t.Errorf("%s should be valid: %v", vectorName, err)
	}
	if !wantValid && err == nil {
		t.Errorf("%s should be invalid", vectorName)
	}
}

func TestProtocolSchemasAndVectors(t *testing.T) {
	eventSchema := loadSchema(t, "event.schema.json")
	validateVector(t, eventSchema, "event-issue-create-activity.json", true)
	validateVector(t, eventSchema, "event-issue-comment-event.json", true)
	validateVector(t, eventSchema, "event-invalid-missing-payload.json", false)

	discoverySchema := loadSchema(t, "discovery.schema.json")
	validateVector(t, discoverySchema, "discovery.json", true)

	actorSchema := loadSchema(t, "actor.schema.json")
	validateVector(t, actorSchema, "actor.json", true)

	repositorySchema := loadSchema(t, "repository.schema.json")
	validateVector(t, repositorySchema, "repository.json", true)
}
