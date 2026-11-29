// Package tools defines what the model can call. Built-in tools and MCP tools both implement Tool,
// so the agent loop treats them the same.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/responses"
)

// Tool is a function the model may call.
type Tool interface {
	Name() string
	// Spec is the function definition sent to the model.
	Spec() responses.ToolUnionParam
	// ReadOnly reports that the tool changes nothing outside the process. Read-only calls from one
	// model turn run concurrently; all others run one at a time, in the order the model made them.
	ReadOnly() bool
	// Run executes one call. An error is not fatal: the agent hands its text back to the model
	// so it can correct itself.
	Run(ctx context.Context, arguments string) (string, error)
}

// Prompt is what the user is shown before a call to a tool that is not read-only runs.
type Prompt struct {
	Summary  string // one line: "Run a shell command"
	Details  string // what is about to happen: a command, a diff, the parameters
	GrantKey string // what "allow for session" covers: calls with the same key; empty covers the whole tool
	Source   string // where the tool comes from, if not this program: for an MCP tool, how its server is run
	Diff     bool   // Details holds a unified diff, which a front-end may colour
}

// Trusted is implemented by a tool that runs without asking: one that the user's configuration allows, or a built-in one
// that only changes the program's own notes (todo).
type Trusted interface {
	Trusted() bool
}

// Titled is implemented by a tool whose name for the API (made to fit its rules) is not the name to show people.
type Titled interface {
	Title() string
}

// Describer is implemented by a tool that writes its own prompt. For any other tool the agent shows the
// arguments as they are.
type Describer interface {
	Describe(arguments string) Prompt
}

// Validator is implemented by a tool that can check a call before the user is asked about it, so that a call that
// could not run is never put to the user. The error is what the model reads.
type Validator interface {
	Validate(arguments string) error
}

// RequestedByUser is implemented by a tool for which a call can be exactly what the user asked for in their own words,
// such as fetching an address they wrote. Such a call runs without asking. messages are the user's, never the model's
// or a tool's.
type RequestedByUser interface {
	RequestedByUser(arguments string, messages []string) bool
}

// Forgetter is implemented by a tool that remembers what the model has seen. The agent calls it when the
// conversation is replaced.
type Forgetter interface {
	Forget()
}

// toolName is what the API takes as a function name; it refuses a whole request that holds any other.
var toolName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// typedTool adapts a plain Go function taking an Args struct into a Tool.
type typedTool[Args any] struct {
	name     string
	readOnly bool
	spec     responses.ToolUnionParam
	schema   *jsonschema.Resolved
	run      func(ctx context.Context, args Args) (string, error)
}

// MustNew builds a Tool from a function. The JSON schema sent to the model comes from the Args struct
// (use `json` tags for names and `jsonschema` tags for descriptions), and the model's arguments are
// decoded into it before run is called. It panics if Args cannot be described as a JSON schema, if the name is one
// the API would refuse, or without a description: programming errors that any test touching the tool will find, like
// regexp.MustCompile.
func MustNew[Args any](name, description string, readOnly bool, run func(ctx context.Context, args Args) (string, error)) Tool {
	if !toolName.MatchString(name) {
		panic(fmt.Sprintf("tool %q: a name is 1 to 64 letters, digits, _ and -", name))
	}
	if strings.TrimSpace(description) == "" {
		panic(fmt.Sprintf("tool %q: it has no description", name))
	}
	params, schema, err := schemaFor[Args]()
	if err != nil {
		panic(fmt.Sprintf("tool %q: %v", name, err))
	}
	spec := responses.ToolParamOfFunction(name, params, false) // not strict: optional fields are allowed
	spec.OfFunction.Description = openai.String(description)
	return typedTool[Args]{name: name, readOnly: readOnly, spec: spec, schema: schema, run: run}
}

func (t typedTool[Args]) Name() string                   { return t.name }
func (t typedTool[Args]) Spec() responses.ToolUnionParam { return t.spec }
func (t typedTool[Args]) ReadOnly() bool                 { return t.readOnly }

// Validate checks that Run could read the arguments: they fit the schema sent to the model, which asks for the
// required fields, and name no other field.
func (t typedTool[Args]) Validate(arguments string) error {
	_, err := t.check(arguments)
	return err
}

func (t typedTool[Args]) check(arguments string) (Args, error) {
	var instance any = map[string]any{}
	if arguments != "" {
		if err := json.Unmarshal([]byte(arguments), &instance); err != nil {
			var none Args
			return none, fmt.Errorf("invalid arguments: not valid JSON: %w", err)
		}
	}
	if err := t.schema.Validate(instance); err != nil {
		var none Args
		return none, fmt.Errorf("invalid arguments: %w", err)
	}
	return decode[Args](arguments)
}

func decode[Args any](arguments string) (Args, error) {
	var args Args
	if arguments != "" {
		// Unknown fields are rejected so the model learns about a misspelt argument instead of silently
		// getting default behaviour.
		dec := json.NewDecoder(strings.NewReader(arguments))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&args); err != nil {
			return args, fmt.Errorf("invalid arguments: %w", err)
		}
	}
	return args, nil
}

func (t typedTool[Args]) Run(ctx context.Context, arguments string) (string, error) {
	args, err := decode[Args](arguments)
	if err != nil {
		return "", err
	}
	return t.run(ctx, args)
}

// schemaFor returns the JSON schema of Args as the generic map the API client expects, and the same schema
// ready to validate arguments with.
func schemaFor[Args any]() (map[string]any, *jsonschema.Resolved, error) {
	schema, err := jsonschema.For[Args](nil)
	if err != nil {
		return nil, nil, fmt.Errorf("building schema: %w", err)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return nil, nil, fmt.Errorf("resolving schema: %w", err)
	}
	data, err := json.Marshal(schema)
	if err != nil {
		return nil, nil, fmt.Errorf("encoding schema: %w", err)
	}
	var params map[string]any
	if err := json.Unmarshal(data, &params); err != nil {
		return nil, nil, fmt.Errorf("decoding schema: %w", err)
	}
	if params["type"] != "object" {
		return nil, nil, fmt.Errorf("args must be a struct, got schema type %v", params["type"])
	}
	dropNullTypes(params)
	// The API rejects an object schema without "properties", which a tool with no arguments would have.
	if _, ok := params["properties"]; !ok {
		params["properties"] = map[string]any{}
	}
	return params, resolved, nil
}

// dropNullTypes turns a type of ["null", X] into X throughout a schema. The library gives that to every slice and
// pointer, and some model servers cannot render it: they leave out what the list holds, and the model guesses the
// field names. Only the definition changes; a null is still accepted when the arguments are checked.
func dropNullTypes(v any) {
	switch v := v.(type) {
	case map[string]any:
		if types, ok := v["type"].([]any); ok && len(types) == 2 {
			for i, t := range types {
				if t == "null" {
					v["type"] = types[1-i]
				}
			}
		}
		for _, child := range v {
			dropNullTypes(child)
		}
	case []any:
		for _, child := range v {
			dropNullTypes(child)
		}
	}
}
