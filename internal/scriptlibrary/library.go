// Package scriptlibrary loads reviewed TypeScript bodies and their contracts from disk.
package scriptlibrary

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/maxfield-allison/pneumatube/internal/runner"
)

const (
	maxManifestBytes = 256 << 10
	maxScripts       = 32
	maxArgumentBytes = 16 << 10
)

var namePattern = regexp.MustCompile(`^script_[a-z0-9_]{1,48}$`)

// ValidName reports whether name has the form Load requires of a saved script's name.
func ValidName(name string) bool { return namePattern.MatchString(name) }

// Entry is a loaded manifest entry. Treat its fields as read-only after Load.
type Entry struct {
	Name         string         `json:"name"`
	Description  string         `json:"description"`
	Owner        string         `json:"owner"`
	Source       string         `json:"source"`
	SHA256       string         `json:"sha256"`
	Functions    []Dependency   `json:"functions"`
	InputSchema  map[string]any `json:"input_schema"`
	OutputSchema map[string]any `json:"output_schema"`

	code   string
	input  *jsonschema.Resolved
	output *jsonschema.Resolved
}

// UnmarshalJSON reads the canonical fields in a saved script entry. Schema objects have
// their own vocabulary and are validated separately when the entry is loaded.
func (e *Entry) UnmarshalJSON(data []byte) error {
	var entry Entry
	if err := decodeObject(data, map[string]any{
		"name": &entry.Name, "description": &entry.Description, "owner": &entry.Owner,
		"source": &entry.Source, "sha256": &entry.SHA256, "functions": &entry.Functions,
		"input_schema": &entry.InputSchema, "output_schema": &entry.OutputSchema,
	}); err != nil {
		return err
	}
	*e = entry
	return nil
}

// Dependency is one upstream function a saved script may call. The manifest writes it as a
// string, which names a function that must be called exactly what its upstream tool is called,
// or as an object, {"function": "<name>", "tool": "<upstream tool>"}, which pins the tool behind
// a function whose name the catalogue adjusted.
type Dependency struct {
	// Function is the function's name in scripts.
	Function string
	// Tool is the exact upstream tool the function must dispatch to. It is empty for the
	// string form, where the tool must carry the function's own name.
	Tool string
}

// UnmarshalJSON reads either manifest form. It refuses an object with a missing, empty or
// unknown field, so a typo cannot turn a pinned dependency into an unpinned one.
func (d *Dependency) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return fmt.Errorf("a function must be a string or an object")
	}
	switch data[0] {
	case '"':
		var name string
		if err := json.Unmarshal(data, &name); err != nil {
			return err
		}
		*d = Dependency{Function: name}
		return nil
	case '{':
		var fields struct {
			Function *string
			Tool     *string
		}
		if err := decodeObject(data, map[string]any{"function": &fields.Function, "tool": &fields.Tool}); err != nil {
			return fmt.Errorf("function object: %w", err)
		}
		if fields.Function == nil || fields.Tool == nil || *fields.Tool == "" {
			return fmt.Errorf(`a function object needs "function" and a non-empty "tool"`)
		}
		*d = Dependency{Function: *fields.Function, Tool: *fields.Tool}
		return nil
	}
	return fmt.Errorf("a function must be a string or an object")
}

// Load validates a version 1 manifest and reads the exact source bytes for its entries.
func Load(path string) ([]Entry, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }() // the directory was opened for reading
	files := root.FS()
	data, err := readFile(files, filepath.Base(path), maxManifestBytes)
	if err != nil {
		return nil, err
	}

	var version int
	var scripts []Entry
	if err := decodeObject(data, map[string]any{"version": &version, "scripts": &scripts}); err != nil {
		return nil, fmt.Errorf("decode script library: %w", err)
	}
	if version != 1 {
		return nil, fmt.Errorf("unsupported script library version %d", version)
	}
	if count := len(scripts); count == 0 || count > maxScripts {
		return nil, fmt.Errorf("script library must contain 1 to %d entries", maxScripts)
	}

	names := make(map[string]bool, len(scripts))
	for i := range scripts {
		e := &scripts[i]
		if !ValidName(e.Name) || names[e.Name] {
			return nil, fmt.Errorf("invalid or duplicate saved script name %q", e.Name)
		}
		names[e.Name] = true
		if err := e.load(files); err != nil {
			return nil, fmt.Errorf("saved script %q: %w", e.Name, err)
		}
	}
	return scripts, nil
}

// decodeObject decodes one object into the given field pointers. The default struct
// decoder would accept case-insensitive keys and silently overwrite repeated fields.
func decodeObject(data []byte, fields map[string]any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	first, err := dec.Token()
	if err != nil {
		return err
	}
	if first != json.Delim('{') {
		return fmt.Errorf("expected a JSON object")
	}
	seen := make(map[string]bool, len(fields))
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := token.(string)
		if !ok {
			return fmt.Errorf("expected a field name")
		}
		field, known := fields[key]
		if !known {
			return fmt.Errorf("unknown field %q", key)
		}
		if seen[key] {
			return fmt.Errorf("duplicate field %q", key)
		}
		seen[key] = true
		if err := dec.Decode(field); err != nil {
			return fmt.Errorf("field %q: %w", key, err)
		}
	}
	if _, err := dec.Token(); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("expected one JSON object")
	}
	return nil
}

func (e *Entry) load(files fs.FS) error {
	if strings.TrimSpace(e.Description) == "" || strings.TrimSpace(e.Owner) == "" {
		return fmt.Errorf("description and owner are required")
	}
	if filepath.Base(e.Source) != e.Source || filepath.Ext(e.Source) != ".ts" {
		return fmt.Errorf("source must name a .ts file beside the manifest")
	}
	functions := make(map[string]bool, len(e.Functions))
	for _, dep := range e.Functions {
		if runner.ValidateFunctionName(dep.Function) != nil || functions[dep.Function] {
			return fmt.Errorf("invalid or duplicate function %q", dep.Function)
		}
		functions[dep.Function] = true
	}
	code, err := readFile(files, e.Source, runner.DefaultMaxCodeBytes)
	if err != nil {
		return err
	}
	if !utf8.Valid(code) || strings.TrimSpace(string(code)) == "" {
		return fmt.Errorf("source must contain a UTF-8 TypeScript body")
	}
	if digest := fmt.Sprintf("%x", sha256.Sum256(code)); digest != e.SHA256 {
		return fmt.Errorf("source SHA-256 differs from the manifest")
	}
	e.code = string(code)
	e.input, err = resolveObjectSchema(e.InputSchema)
	if err != nil {
		return fmt.Errorf("input_schema: %w", err)
	}
	e.output, err = resolveObjectSchema(e.OutputSchema)
	if err != nil {
		return fmt.Errorf("output_schema: %w", err)
	}
	return nil
}

func readFile(files fs.FS, name string, limit int64) ([]byte, error) {
	// Refuse a non-regular file before opening it, which can block for a pipe.
	info, err := fs.Stat(files, name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, fmt.Errorf("%q must be a regular file no larger than %d bytes", name, limit)
	}
	file, err := files.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }() // the file was opened for reading
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%q is larger than %d bytes", name, limit)
	}
	return data, err
}

func resolveObjectSchema(fields map[string]any) (*jsonschema.Resolved, error) {
	raw, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(raw, &schema); err != nil {
		return nil, err
	}
	if schema.Type != typeObject {
		return nil, fmt.Errorf("schema must declare type object")
	}
	return schema.Resolve(nil)
}

// SourceCode returns the reviewed body, without the run-specific argument binding.
func (e Entry) SourceCode() string { return e.code }

// Bind validates the supplied object and makes it available as args to the TypeScript body.
// Omitted or null arguments are an empty object. The error for refused arguments names fields
// and what the schema expects, never a value.
func (e Entry) Bind(arguments json.RawMessage) (string, error) {
	if len(arguments) > maxArgumentBytes {
		return "", fmt.Errorf("saved script arguments exceed %d bytes", maxArgumentBytes)
	}
	if trimmed := bytes.TrimSpace(arguments); len(trimmed) == 0 || string(trimmed) == "null" {
		arguments = json.RawMessage("{}")
	}
	if err := validateObject(e.input, arguments); err != nil {
		// The validator's error quotes argument values, so it is replaced, not wrapped.
		return "", argumentError(e.input.Schema(), arguments)
	}
	// Quote the JSON text as a TypeScript string literal so its contents stay data.
	encoded, _ := json.Marshal(string(arguments)) // marshaling a string cannot fail
	return "const args = JSON.parse(" + string(encoded) + ");\n" + e.code, nil
}

// ValidateResult checks that a result is an object matching the entry's output schema.
func (e Entry) ValidateResult(result json.RawMessage) error {
	return validateObject(e.output, result)
}

func validateObject(schema *jsonschema.Resolved, raw json.RawMessage) error {
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	if value == nil {
		return fmt.Errorf("expected an object")
	}
	return schema.Validate(value)
}
