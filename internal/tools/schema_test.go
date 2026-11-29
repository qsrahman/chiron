package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

type listArgs struct {
	Items []struct {
		Tags []string `json:"tags"`
		Note *string  `json:"note,omitempty"`
	} `json:"items"`
	Type *int `json:"type,omitempty"` // a field may be called what a schema calls its own keyword
}

// Some model servers drop what a type of ["null","array"] describes, and the model then guesses the field names.
func TestTheDefinitionOffersNoNullAsAnotherType(t *testing.T) {
	tool := MustNew("list", "takes lists", true, func(context.Context, listArgs) (string, error) { return "", nil })

	data, err := json.Marshal(tool.Spec().OfFunction.Parameters)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"null"`) {
		t.Errorf("the definition holds a nullable type: %s", data)
	}
	for _, want := range []string{`"type":"array"`, `"tags":{"items":{"type":"string"},"type":"array"}`, `"note":{"type":"string"}`, `"type":{"type":"integer"}`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("the definition lacks %s: %s", want, data)
		}
	}
	// What is accepted is as before: a null for a list or an optional value is not an error.
	if err := tool.(Validator).Validate(`{"items":null,"type":null}`); err != nil {
		t.Errorf("Validate: %v", err)
	}
}

func TestTheTodoListIsOfferedAsAPlainArray(t *testing.T) {
	params := NewTodoTool(&TodoList{}).Spec().OfFunction.Parameters

	todos := params["properties"].(map[string]any)["todos"].(map[string]any)

	if todos["type"] != "array" {
		t.Errorf("type = %v, want array", todos["type"])
	}
}
